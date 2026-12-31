package queue

import (
	"fmt"
	"net/http"

	"github.com/webitel/engine/pkg/wbt/flow"
	"github.com/webitel/wlog"

	"github.com/webitel/call_center/agent_manager"
	"github.com/webitel/call_center/call_manager"
	"github.com/webitel/call_center/chat"
	"github.com/webitel/call_center/model"
)

const (
	queueTypeInboundStr     = "inbound"
	queueTypePredictiveStr  = "predictive"
	queueTypeProgressiveStr = "progressive"
)

type QueueObject interface {
	Name() string
	IsExpire(int64) bool
	TypeName() string
	Manager() *Manager

	DistributeAttempt(attempt *Attempt) *model.AppError

	Variables() map[string]string
	Domain() string
	DomainId() int64
	Channel() string
	Id() int
	AppId() string

	Leaving(attempt *Attempt)

	ProcessingTransfer() bool
	Processing() bool
	ProcessingSec() uint32
	ProcessingAutosave() bool
	ProcessingRenewalSec() uint32
	Hook(name string, at *Attempt)
	Endless() bool

	DoSchemaId() *int32
	AfterSchemaId() *int32
	HasForm() bool
	StartProcessingForm(attempt *Attempt)
	AutoAnswer() bool
	AutoAnswerValue() any
	RingtoneUri() string
	Log() *wlog.Logger

	ProlongationSteps() uint32
	IsProlongationEnabled() bool
	ProlongationSec() uint32
	IsProlongationTimeoutRetry() bool
}

type BaseQueue struct {
	channel                    string
	id                         int
	updatedAt                  int64
	domainId                   int64
	domainName                 string
	typeId                     int8
	name                       string
	resourceManager            *ResourceManager
	queueManager               *Manager
	variables                  map[string]string
	teamId                     *int
	schemaId                   *int
	ringtone                   *model.RingtoneFile
	doSchema                   *int32
	afterSchemaId              *int32
	formSchemaId               *int
	processing                 bool
	processingSec              uint32
	processingRenewalSec       uint32
	endless                    bool
	hooks                      HookHub
	amdPlaybackFile            *model.RingtoneFile
	log                        *wlog.Logger
	prolongationSteps          uint32
	isProlongationEnabled      bool
	prolongationSec            uint32
	isProlongationTimeoutRetry bool
	processingAutosave         bool
	agentRingtone              string
}

func NewBaseQueue(queueManager *Manager, resourceManager *ResourceManager, settings *model.Queue) BaseQueue {
	base := BaseQueue{
		channel:              settings.Channel(),
		id:                   settings.Id,
		updatedAt:            settings.UpdatedAt,
		domainId:             settings.DomainId,
		domainName:           settings.DomainName,
		typeId:               int8(settings.Type),
		name:                 settings.Name,
		resourceManager:      resourceManager,
		queueManager:         queueManager,
		variables:            settings.Variables,
		teamId:               settings.TeamId,
		schemaId:             settings.SchemaId,
		doSchema:             settings.DoSchemaId,
		afterSchemaId:        settings.AfterSchemaId,
		formSchemaId:         settings.FormSchemaId,
		processing:           settings.Processing,
		processingSec:        settings.ProcessingSec,
		processingAutosave:   settings.ProcessingAutosave,
		processingRenewalSec: settings.ProcessingRenewalSec,
		endless:              settings.Endless,
		hooks:                NewHookHub(settings.Hooks),
		log: queueManager.log.With(
			wlog.Int("queue_id", settings.Id),
			wlog.Int64("domain_id", settings.DomainId),
			wlog.String("channel", settings.Channel()),
		),
		prolongationSteps:          settings.ProlongationRepeats,
		isProlongationEnabled:      settings.IsProlongationEnabled,
		prolongationSec:            settings.ProlongationSec,
		isProlongationTimeoutRetry: settings.IsProlongationTimeoutRetry,
	}

	if settings.RingtoneId != nil && settings.RingtoneType != nil {
		base.ringtone = &model.RingtoneFile{
			Id:   *settings.RingtoneId,
			Type: *settings.RingtoneType,
		}
	}

	if settings.AgentRingtone != nil {
		base.agentRingtone = *settings.AgentRingtone
	}

	if settings.AmdPlaybackFile != nil {
		base.amdPlaybackFile = settings.AmdPlaybackFile
	}

	if settings.GranteeId != nil {
		base.variables[model.CallVariableGrantee] = fmt.Sprintf("%d", *settings.GranteeId)
	}

	return base
}

func NewQueue(queueManager *Manager, resourceManager *ResourceManager, settings *model.Queue) (QueueObject, *model.AppError) {
	base := NewBaseQueue(queueManager, resourceManager, settings)

	switch settings.Type {
	case model.QueueTypeOfflineCall:
		return NewOfflineCallQueue(CallingQueue{
			BaseQueue:   base,
			HoldMusic:   settings.HoldMusic,
			granteeId:   settings.GranteeId,
			bridgeSleep: queueManager.bridgeSleep,
		}, OfflineSettingsFromBytes(settings.Payload)), nil

	case model.QueueTypeInboundCall:
		inboundSettings := model.QueueInboundSettingsFromBytes(settings.Payload)
		return NewInboundQueue(CallingQueue{
			BaseQueue:   base,
			HoldMusic:   settings.HoldMusic,
			granteeId:   settings.GranteeId,
			bridgeSleep: queueManager.bridgeSleep,
		}, inboundSettings), nil

	case model.QueueTypeIVRCall:
		return NewIVRQueue(CallingQueue{
			BaseQueue:   base,
			HoldMusic:   settings.HoldMusic,
			granteeId:   settings.GranteeId,
			bridgeSleep: queueManager.bridgeSleep,
		}, IVRSettingsFromBytes(settings.Payload)), nil

	case model.QueueTypePreviewCall:
		return NewPreviewCallQueue(CallingQueue{
			BaseQueue:   base,
			HoldMusic:   settings.HoldMusic,
			granteeId:   settings.GranteeId,
			bridgeSleep: queueManager.bridgeSleep,
		}, PreviewSettingsFromBytes(settings.Payload)), nil

	case model.QueueTypeProgressiveCall:
		return NewProgressiveCallQueue(CallingQueue{
			BaseQueue:   base,
			HoldMusic:   settings.HoldMusic,
			granteeId:   settings.GranteeId,
			bridgeSleep: queueManager.bridgeSleep,
		}, ProgressiveSettingsFromBytes(settings.Payload)), nil

	case model.QueueTypePredictCall:
		return NewPredictCallQueue(CallingQueue{
			BaseQueue:   base,
			HoldMusic:   settings.HoldMusic,
			granteeId:   settings.GranteeId,
			bridgeSleep: queueManager.bridgeSleep,
		}, PredictCallQueueSettingsFromBytes(settings.Payload)), nil

	case model.QueueTypeInboundChat:
		return NewInboundChatQueue(base, InboundChatQueueFromBytes(settings.Payload)), nil

	case model.QueueTypeAgentTask:
		return NewTaskInboundQueue(base, TaskInboundSettingsFromBytes(settings.Payload)), nil

	case model.QueueTypeOutboundTask:
		return NewTaskOutboundQueue(base, TaskOutboundQueueSettingsFromBytes(settings.Payload)), nil
	case model.QueueTypeInboundIM:
		return NewInboundIMQueue(base, InboundIMQueueFromBytes(settings.Payload)), nil
	case model.QueueTypeInboundEmail:
		return NewInboundEmailQueue(base), nil

	default:
		return nil, model.NewAppError("Dialing.NewQueue", "dialing.queue.new_queue.app_error", nil,
			fmt.Sprintf("Queue type %v not implement", settings.Type), http.StatusInternalServerError)
	}
}

func (queue *BaseQueue) ProcessingAutosave() bool { return queue.processingAutosave }

func (queue *BaseQueue) HasForm() bool {
	return queue.formSchemaId != nil && queue.Processing()
}

func (queue *BaseQueue) Log() *wlog.Logger {
	if queue.log == nil {
		queue.log = wlog.GlobalLogger() // TODO
		queue.log.Error("not found logger")
	}

	return queue.log
}

func (queue *BaseQueue) Manager() *Manager {
	return queue.queueManager
}

func (queue *BaseQueue) DoSchemaId() *int32 {
	return queue.doSchema
}

func (queue *BaseQueue) AfterSchemaId() *int32 {
	return queue.afterSchemaId
}

func (queue *BaseQueue) AppId() string {
	return queue.queueManager.app.GetInstanceId()
}

func (queue *BaseQueue) IsExpire(updatedAt int64) bool {
	return queue.updatedAt != updatedAt
}

func (queue *BaseQueue) FlowManager() flow.FlowManager {
	return queue.queueManager.app.FlowManager()
}

func (queue *BaseQueue) Name() string {
	return queue.name
}

func (queue *BaseQueue) TeamManager() *teamManager {
	return queue.queueManager.teamManager
}

func (queue *BaseQueue) GetTeam(attempt *Attempt) (*agentTeam, *model.AppError) {
	if attempt.agent != nil {
		return queue.TeamManager().GetTeam(attempt.agent.TeamId(), attempt.TeamUpdatedAt())
	}

	return nil, model.NewAppError("BaseQueue.GetTeam", "queue.team.get_by_id.app_error", nil, "Not found parameters", http.StatusInternalServerError)
}

func (queue *BaseQueue) Processing() bool {
	return queue.processing
}

func (queue *BaseQueue) ProlongationSteps() uint32 {
	return queue.prolongationSteps
}

func (queue *BaseQueue) IsProlongationEnabled() bool {
	return queue.isProlongationEnabled
}

func (queue *BaseQueue) ProlongationSec() uint32 {
	return queue.prolongationSec
}

func (queue *BaseQueue) IsProlongationTimeoutRetry() bool {
	return queue.isProlongationTimeoutRetry
}

func (queue *BaseQueue) ProcessingSec() uint32 {
	return queue.processingSec
}

func (queue *BaseQueue) ProcessingRenewalSec() uint32 {
	return queue.processingRenewalSec
}

func (queue *BaseQueue) TypeName() string {
	switch queue.typeId {
	case model.QueueTypeOfflineCall:
		return "offline"
	case model.QueueTypeInboundCall:
		return queueTypeInboundStr
	case model.QueueTypeIVRCall:
		return "ivr"
	case model.QueueTypePreviewCall:
		return "preview"
	case model.QueueTypeProgressiveCall:
		return queueTypeProgressiveStr
	case model.QueueTypePredictCall:
		return queueTypePredictiveStr
	case model.QueueTypeInboundChat:
		return "inbound chat"
	case model.QueueTypeAgentTask:
		return "task"
	case model.QueueTypeOutboundTask:
		return "outbound_task"
	case model.QueueTypeInboundIM:
		return "im"
	case model.QueueTypeOutboundCall:
		return "outbound_call"
	case model.QueueTypeInboundEmail:
		return "inbound_email"
	default:
		return "NOT_IMPLEMENT"
	}
}

func (queue *BaseQueue) Variables() map[string]string {
	return queue.variables
}

func (queue *BaseQueue) SetVariable(name, val string) {
	if queue.variables == nil {
		queue.variables = make(map[string]string)
	}

	queue.variables[name] = val
}

// GetVariable todo mutex
func (queue *BaseQueue) GetVariable(name string) string {
	if queue.variables == nil {
		return ""
	}
	v, _ := queue.variables[name]
	return v
}

func (queue *BaseQueue) DelVariable(name string) {
	delete(queue.variables, name)
}

// TODO create queue parameter auto_answer

func (q *BaseQueue) AutoAnswer() bool {
	if q.variables != nil {
		if v, ok := q.variables[model.QueueAutoAnswerVariable]; ok && (v != "false") {
			return true
		}
	}

	return false
}

func (q *BaseQueue) AutoAnswerValue() any {
	if v, ok := q.variables[model.QueueAutoAnswerVariable]; ok {
		return v
	}

	return nil
}

func (q *BaseQueue) Domain() string {
	return q.domainName
}

func (q *BaseQueue) DomainId() int64 {
	return q.domainId
}

func (queue *BaseQueue) Id() int {
	return queue.id
}

func (queue *BaseQueue) CallManager() call_manager.CallManager {
	return queue.queueManager.callManager
}

func (queue *BaseQueue) ChatManager() *chat.ChatManager {
	return queue.queueManager.app.ChatManager()
}

func (queue *BaseQueue) AgentManager() agent_manager.AgentManager {
	return queue.queueManager.agentManager
}

func (queue *BaseQueue) Channel() string {
	return queue.channel
}

func (queue *BaseQueue) Endless() bool {
	return queue.endless
}

func (queue *BaseQueue) StartProcessingForm(attempt *Attempt) {
	// TODO bug if processing && formSchemaId isnull
	if queue.formSchemaId != nil && queue.Processing() && !attempt.ProcessingFormStarted() {
		go queue.queueManager.StartProcessingForm(*queue.formSchemaId, attempt)
	}
}

// todo config
func (qeueu *BaseQueue) ProcessingTransfer() bool {
	return false
}

func (queue *BaseQueue) Leaving(attempt *Attempt) {
	queue.queueManager.LeavingMember(attempt)
}

func (tm *agentTeam) Distribute(queue QueueObject, agent agent_manager.AgentObject, e model.Event) {
	if err := tm.teamManager.mq.AgentChannelEvent(queue.Channel(), queue.DomainId(), queue.Id(), agent.UserId(), e); err != nil {
		agent.Log().Error(err.Error(),
			wlog.Err(err),
			wlog.Int("queue_id", queue.Id()),
		)
	}
}

func (tm *agentTeam) Offering(attempt *Attempt, agent agent_manager.AgentObject, aChannel, mChannel Channel) {
	agentId := model.NewInt(agent.Id())
	agentCallId := model.NewString(aChannel.Id())
	var mCallId *string = nil
	if mChannel != nil {
		mCallId = model.NewString(mChannel.Id())
	}

	timestamp, err := tm.teamManager.store.Member().SetAttemptOffering(attempt.Id(), agentId, agentCallId, mCallId, &attempt.communication.Destination, attempt.communication.Display)
	if err != nil {
		attempt.log.Error(err.Error(),
			wlog.Err(err),
		)
		return
	}
	attempt.SetState(model.MemberStateOffering)
	e := NewOfferingEvent(attempt, agent.UserId(), timestamp, aChannel, mChannel)
	err = tm.teamManager.mq.AgentChannelEvent(attempt.channel, attempt.domainId, attempt.QueueId(), agent.UserId(), e)
	if err != nil {
		attempt.log.Error(err.Error(),
			wlog.Err(err),
		)
		return
	}
}

// TODO!!!!! ADD FAILED
func (tm *agentTeam) Cancel(attempt *Attempt, agent agent_manager.AgentObject) {
	if _, ok := attempt.AfterDistributeSchema(); ok {
		// TODO
	}

	res, err := tm.teamManager.store.Member().SetAttemptAbandonedWithParams(attempt.Id(),
		attempt.maxAttempts, attempt.waitBetween, nil, attempt.perNumbers, attempt.excludeCurrNumber, attempt.redial,
		attempt.description, attempt.stickyAgentId)
	if err != nil {
		attempt.log.Error(err.Error(),
			wlog.Err(err),
		)

		return
	}

	if res.MemberStopCause != nil {
		attempt.SetMemberStopCause(res.MemberStopCause)
	}

	attId := model.NewInt64(attempt.Id())
	e := NewWaitingChannelEvent(attempt.channel, agent.UserId(), attId, res.Timestamp)
	err = tm.teamManager.mq.AgentChannelEvent(attempt.channel, attempt.domainId, attempt.QueueId(), agent.UserId(), e)
	if err != nil {
		attempt.log.Error(err.Error(),
			wlog.Err(err),
		)
	}
}

func (queue *BaseQueue) RingtoneUri() string {
	if queue.ringtone != nil {
		return queue.queueManager.callManager.MediaUri(queue.domainId, queue.ringtone.Id, queue.ringtone.Type)
	}

	return ""
}

func isQueueHoldingCaller(qt string) bool {
	switch qt {
	case queueTypeInboundStr, queueTypePredictiveStr, queueTypeProgressiveStr:
		return true
	default:
		return false
	}
}
