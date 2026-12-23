package call_manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/webitel/call_center/external_commands"
	"github.com/webitel/call_center/model"
	"github.com/webitel/call_center/mq"
	"github.com/webitel/call_center/utils"
	"github.com/webitel/engine/pkg/discovery"
	"github.com/webitel/storage/pkg/sysurl"
	"github.com/webitel/wlog"
)

const (
	MAX_CALL_CACHE        = 50000
	MAX_CALL_EXPIRE_CACHE = 60 * 60 * 24 //day

	WATCHER_INTERVAL = 1000 * 5 // 30s
)

var (
	ErrNoConnection = errors.New("no freeswitch connection registered")
	ErrNotReady     = errors.New("no freeswitch connection is ready")
)

type CallManager interface {
	Start()
	Stop()
	ActiveCalls() int
	NewCall(callRequest *model.CallRequest) (Call, *model.AppError)
	GetCall(id string) (Call, bool)
	InboundCallQueue(call *model.Call, ringtone string, vars map[string]string) (Call, *model.AppError)
	ConnectCall(call *model.Call, ringtone string) (Call, *model.AppError)
	CountConnection() int
	Ready(ctx context.Context) error
	GetFlowUri() string
	RingtoneUri(domainId int64, id int, mimeType string) string
	MediaUri(domainId int64, id int, mimeType string) string
	RecordSessionUri(domainId int64, id, from, destination string) string
	HangupManyCall(cause string, ids ...string)
	HangupById(id, node string) *model.AppError
}

type CallManagerImpl struct {
	nodeId string

	serviceDiscovery discovery.ServiceDiscovery
	poolConnections  discovery.Pool

	flowSocketUri string

	mq        mq.MQ
	calls     utils.ObjectCache
	stop      chan struct{}
	stopped   chan struct{}
	watcher   *utils.Watcher
	proxy     string
	cdr       string
	sysurl    *sysurl.Builder
	startOnce sync.Once
	log       *wlog.Logger
}

func NewCallManager(nodeId string, serviceDiscovery discovery.ServiceDiscovery, mq mq.MQ, sysURL *sysurl.Builder, log *wlog.Logger) CallManager {
	return &CallManagerImpl{
		nodeId: nodeId,
		sysurl: sysURL,
		log: log.With(
			wlog.Namespace("context"),
			wlog.String("name", "call manager"),
		),
		poolConnections:  discovery.NewPoolConnections(),
		serviceDiscovery: serviceDiscovery,
		mq:               mq,
		stop:             make(chan struct{}),
		stopped:          make(chan struct{}),
		calls:            utils.NewLruWithParams(MAX_CALL_CACHE, "CallManager", MAX_CALL_EXPIRE_CACHE, ""),
	}
}

func (cm *CallManagerImpl) Start() {
	cm.log.Debug("starting call manager service")

	if services, err := cm.serviceDiscovery.GetByName(model.CLUSTER_CALL_SERVICE_NAME); err != nil {
		panic(err) //TODO
	} else {
		for _, v := range services {
			cm.registerConnection(v)
		}
	}

	cm.startOnce.Do(func() {
		cm.watcher = utils.MakeWatcher("CallManager", WATCHER_INTERVAL, cm.wakeUp)
		go cm.watcher.Start()
		go func() {
			defer func() {
				cm.log.Debug("stopped CallManager")
				close(cm.stopped)
			}()

			for {
				select {
				case <-cm.stop:
					cm.log.Debug("callManager received stop signal")
					return
				case e, ok := <-cm.mq.ConsumeCallEvent():
					if !ok {
						return
					}
					go cm.handleCallAction(e)
				}
			}
		}()
	})
}

func (cm *CallManagerImpl) Stop() {
	cm.log.Debug("callManager Stopping")

	if cm.watcher != nil {
		cm.watcher.Stop()
	}

	if cm.poolConnections != nil {
		cm.poolConnections.CloseAllConnections()
	}

	close(cm.stop)
	<-cm.stopped
}

func DUMP(i interface{}) string {
	s, _ := json.MarshalIndent(i, "", "\t")
	wlog.Error(string(s))
	return string(s)
}

func (cm *CallManagerImpl) NewCall(callRequest *model.CallRequest) (Call, *model.AppError) {
	api, err := cm.getApiConnection()
	if err != nil {
		return nil, err
	}
	return NewCall(CALL_DIRECTION_OUTBOUND, callRequest, cm, api), nil
}

func (cm *CallManagerImpl) HangupManyCall(cause string, ids ...string) {
	var ok bool
	var call interface{}

	for _, id := range ids {
		if call, ok = cm.calls.Get(id); ok {
			call.(Call).Hangup(cause, false, nil)
		}
	}
}

func (cm *CallManagerImpl) HangupById(id, node string) *model.AppError {
	cli, err := cm.getApiConnectionById(node)

	if err != nil {
		return err
	}

	return cli.HangupCall(id, model.CALL_HANGUP_LOSE_RACE, false, nil)
}

func (cm *CallManagerImpl) InboundCallQueue(call *model.Call, ringtone string, vars map[string]string) (Call, *model.AppError) {
	cli, err := cm.getApiConnectionById(call.AppId)
	if err != nil {
		return nil, err
	}

	err = cli.JoinQueue(context.Background(), call.Id, ringtone, model.UnionStringMaps(vars, map[string]string{
		model.QUEUE_NODE_ID_FIELD: cm.nodeId,
		"cc_result":               "abandoned",
	}))

	if err != nil {
		return nil, err
	}

	if c, ok := cm.calls.Get(call.Id); ok {
		cc := c.(Call)
		if cc.Direction() == CALL_DIRECTION_OUTBOUND {
			err = cc.UpdateCid()
		}
		cc.ResetBridge()
		cm.log.Debug(fmt.Sprintf("call %s is queue", call.Id),
			wlog.String("call_id", call.Id),
		)
		return cc, err
	}

	res := &CallImpl{
		callRequest: nil,
		id:          call.Id,
		api:         cli,
		cm:          cm,
		hangupCh:    make(chan struct{}),
		chState:     make(chan CallState, 5),
		acceptAt:    call.AnsweredAt,
		ringingAt:   call.CreatedAt,
		state:       CALL_STATE_ACCEPT, //FIXME
		log: cm.log.With(
			wlog.String("call_id", call.Id),
			wlog.String("connection", cli.Name()),
		),
	}

	if call.Direction == model.CALL_DIRECTION_OUTBOUND {
		res.direction = model.CALL_DIRECTION_OUTBOUND
	} else {
		res.direction = model.CALL_DIRECTION_INBOUND
	}

	res.info = model.CallActionInfo{
		GatewayId:   nil,
		UserId:      nil,
		Direction:   call.Direction,
		Destination: call.Destination,
		From: &model.CallEndpoint{
			Type:   "dest",
			Id:     call.FromNumber,
			Number: call.FromNumber,
			Name:   call.FromName,
		},
		To:       nil,
		ParentId: nil,
		Payload:  nil,
	}

	cm.saveToCacheCall(res)

	res.log.Debug(fmt.Sprintf("[%s] call %s init request", res.NodeName(), res.Id()))

	return res, nil
}

func (cm *CallManagerImpl) ConnectCall(call *model.Call, ringtone string) (Call, *model.AppError) {
	var err *model.AppError
	var cli model.CallCommands

	if c, ok := cm.calls.Get(call.Id); ok {
		cc := c.(Call)
		if cc.Direction() == CALL_DIRECTION_OUTBOUND {
			err = cc.UpdateCid()
		}
		cc.ResetBridge()
		cc.Log().Debug(fmt.Sprintf("call %s is queue", call.Id))
		return cc, err
	}

	cli, err = cm.getApiConnectionById(call.AppId)
	if err != nil {
		return nil, err
	}

	err = cli.JoinQueue(context.Background(), call.Id, ringtone, map[string]string{
		model.QUEUE_NODE_ID_FIELD: cm.nodeId,
		"cc_result":               "abandoned",
	})

	if err != nil {
		return nil, err
	}

	res := &CallImpl{
		callRequest: nil,
		id:          call.Id,
		api:         cli,
		cm:          cm,
		hangupCh:    make(chan struct{}),
		chState:     make(chan CallState, 5),
		acceptAt:    call.AnsweredAt,
		ringingAt:   call.CreatedAt,
		state:       CALL_STATE_ACCEPT, //FIXME
		log: cm.log.With(
			wlog.String("call_id", call.Id),
			wlog.String("connection", cli.Name()),
		),
	}

	if call.Direction == model.CALL_DIRECTION_OUTBOUND {
		res.direction = model.CALL_DIRECTION_OUTBOUND
	} else {
		res.direction = model.CALL_DIRECTION_INBOUND
	}

	res.info = model.CallActionInfo{
		GatewayId:   nil,
		UserId:      nil,
		Direction:   call.Direction,
		Destination: call.Destination,
		From: &model.CallEndpoint{
			Type:   "dest",
			Id:     call.FromNumber,
			Number: call.FromNumber,
			Name:   call.FromName,
		},
		To:       nil,
		ParentId: call.ParentId,
		Payload:  nil,
	}

	//todo
	cli.SetCallVariables(call.Id, map[string]string{
		model.QUEUE_NODE_ID_FIELD: cm.nodeId,
		"cc_result":               "abandoned",
	})

	cm.saveToCacheCall(res)

	res.log.Debug(fmt.Sprintf("[%s] call %s init request", res.NodeName(), res.Id()))

	return res, nil
}

func (cm *CallManagerImpl) ActiveCalls() int {
	return cm.calls.Len()
}

func (cm *CallManagerImpl) GetCall(id string) (Call, bool) {
	if call, ok := cm.calls.Get(id); ok {
		return call.(Call), true
	}
	return nil, false
}

func (cm *CallManagerImpl) GetFlowUri() string {
	return "socket " + cm.flowSocketUri
}

func (cm *CallManagerImpl) RingtoneUri(domainId int64, id int, mimeType string) string {
	return cm.mediaStreamUri(cm.cdr, domainId, id, mimeType)
}

func (cm *CallManagerImpl) MediaUri(domainId int64, id int, mimeType string) string {
	return cm.mediaStreamUri("$${cdr_url}", domainId, id, mimeType)
}

func (cm *CallManagerImpl) RecordSessionUri(domainId int64, id, from, destination string) string {
	link, err := cm.sysurl.RecordingUpload(domainId, id, recordFileName(from, destination), "mp3", nil)
	if err != nil {
		cm.log.Error("build record session link", wlog.Err(err))
		return ""
	}

	return "http_cache://http://$${cdr_url}" + link
}

// recordFileName returns the recording name escaped for a query value.
func recordFileName(from, destination string) string {
	return fmt.Sprintf("%d_%s_%s.mp3", time.Now().Unix(), escapeQueryValue(from), escapeQueryValue(destination))
}

func escapeQueryValue(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

func (cm *CallManagerImpl) mediaStreamUri(host string, domainId int64, id int, mimeType string) string {
	var protocol, format string
	switch mimeType {
	case "audio/mp3", "audio/mpeg":
		protocol, format = "shout://", "mp3"
	case "audio/wav":
		protocol, format = "http_cache://http://", "wav"
	default:
		return ""
	}

	link, err := cm.sysurl.MediaStream(domainId, int64(id), format)
	if err != nil {
		cm.log.Error("build media stream link", wlog.Err(err))
		return ""
	}

	return protocol + host + link
}

func (cm *CallManagerImpl) registerConnection(v *discovery.ServiceConnection) {
	var version, cdr string
	var sps int
	client, err := external_commands.NewCallConnection(v.Id, fmt.Sprintf("%s:%d", v.Host, v.Port))
	if err != nil {
		cm.log.Error(fmt.Sprintf("connection %s error: %s", v.Id, err.Error()),
			wlog.Err(err),
		)
		return
	}

	if version, err = client.GetServerVersion(); err != nil {
		cm.log.Error(fmt.Sprintf("connection %s get version error: %s", v.Id, err.Error()),
			wlog.Err(err),
		)
		return
	}

	if sps, err = client.GetRemoteSps(); err != nil {
		cm.log.Error(fmt.Sprintf("connection %s get SPS error: %s", v.Id, err.Error()),
			wlog.Err(err),
		)
		return
	}

	if cdr, err = client.GetCdrUri(); err != nil {
		cm.log.Error(fmt.Sprintf("connection %s get CDR error: %s", v.Id, err.Error()),
			wlog.Err(err),
		)
		return
	}

	if cm.cdr == "" {
		cm.cdr = cdr
	}

	client.SetConnectionSps(sps)

	//FIXME add connection proxy value
	cm.proxy, err = client.GetParameter("outbound_sip_proxy")
	if err != nil {
		cm.log.Error(fmt.Sprintf("connection %s get proxy error: %s", v.Id, err.Error()),
			wlog.Err(err),
		)
		return
	}

	if cm.flowSocketUri == "" {
		if cm.flowSocketUri, err = client.GetSocketUri(); err != nil {
			cm.log.Error(fmt.Sprintf("connection %s get flow uri error: %s", v.Id, err.Error()),
				wlog.Err(err),
			)
			return
		}
	}

	cm.poolConnections.Append(client)
	cm.log.Debug(fmt.Sprintf("register connection %s [%s] [sps=%d]", client.Name(), version, sps))
}

func (cm *CallManagerImpl) getApiConnection() (model.CallCommands, *model.AppError) {
	conn, err := cm.poolConnections.Get(discovery.StrategyRoundRobin)
	if err != nil {
		return nil, model.NewAppError("CallManager", "call_manager.get_client.app_error", nil, err.Error(), http.StatusInternalServerError)
	}
	return conn.(model.CallCommands), nil
}

func (cm *CallManagerImpl) getApiConnectionById(id string) (model.CallCommands, *model.AppError) {
	conn, err := cm.poolConnections.GetById(id)
	if err != nil {
		return nil, model.NewAppError("CallManager", "call_manager.get_client.app_error", nil, err.Error(), http.StatusInternalServerError)
	}
	return conn.(model.CallCommands), nil
}

func (cm *CallManagerImpl) wakeUp() {
	list, err := cm.serviceDiscovery.GetByName(model.CLUSTER_CALL_SERVICE_NAME)
	if err != nil {
		cm.log.Error(err.Error(),
			wlog.Err(err),
		)
		return
	}

	for _, v := range list {
		if _, err := cm.poolConnections.GetById(v.Id); err == discovery.ErrNotFoundConnection {
			cm.registerConnection(v)
		}
	}
	cm.poolConnections.RecheckConnections(list.Ids())
}

func (cm *CallManagerImpl) saveToCacheCall(call Call) {
	call.Log().Debug(fmt.Sprintf("[%s] call %s save to store", call.NodeName(), call.Id()))
	cm.calls.AddWithDefaultExpires(call.Id(), call)
}

func (cm *CallManagerImpl) removeFromCacheCall(call Call) {
	call.Log().Debug(fmt.Sprintf("[%s] call %s remove from store", call.NodeName(), call.Id()))
	cm.calls.Remove(call.Id())
}

func (cm *CallManagerImpl) CountConnection() int {
	return len(cm.poolConnections.All())
}

// Ready reports whether any FreeSWITCH connection is usable. All, not
// getApiConnection: that advances the round-robin marker used by real calls.
func (cm *CallManagerImpl) Ready(context.Context) error {
	conns := cm.poolConnections.All()
	if len(conns) == 0 {
		return ErrNoConnection
	}

	for _, conn := range conns {
		if conn != nil && conn.Ready() {
			return nil
		}
	}

	return ErrNotReady
}
