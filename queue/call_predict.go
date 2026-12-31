package queue

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/webitel/wlog"

	"github.com/webitel/call_center/agent_manager"
	"github.com/webitel/call_center/call_manager"
	"github.com/webitel/call_center/model"
)

const (
	maxRetryCount = 10
	maxRetrySleep = 60 * 1000
)

type PredictCallQueueSettings struct {
	Recordings bool `json:"recordings"`
	RecordMono bool `json:"record_mono"`
	RecordAll  bool `json:"record_all"`

	MaxWaitTime            uint16 `json:"max_wait_time"`
	WaitBetweenRetries     uint64 `json:"wait_between_retries"`
	WaitBetweenRetriesDesc bool   `json:"wait_between_retries_desc"`
	MaxAttempts            uint   `json:"max_attempts"`
	PerNumbers             bool   `json:"per_numbers"`
	// SequentialCommunications: одна спроба по черзі набирає всі комунікації
	// абонента (за priority), доки хтось не відповість. Вимкнено -> одна
	// комунікація на спробу, як раніше. payload.sequential_communications
	SequentialCommunications bool `json:"sequential_communications"`
	// CommunicationTimeouts: час дозвону окремо для типу комунікації.
	// Тип без запису -> OriginateTimeout. payload.communication_timeouts
	CommunicationTimeouts []PredictCommunicationTimeout `json:"communication_timeouts"`
	OriginateTimeout      uint16                        `json:"originate_timeout"`
	RetryAbandoned        bool                          `json:"retry_abandoned"`
	AllowGreetingAgent    bool                          `json:"allow_greeting_agent"`
	Amd                   *model.QueueAmdSettings       `json:"amd"`

	// HoldReservedAgent: не звільняти зарезервованого агента на відповіді
	// абонента, якщо він на цей момент справді вільний. Вимкнено -> поведінка
	// повністю як до правки. Вмикається per-queue: payload.hold_reserved_agent
	HoldReservedAgent bool `json:"hold_reserved_agent"`

	// WaitAgentSchemaId: схема, що запускається, коли абонент відповів, але за
	// MaxWaitTime оператор не звільнився. Не задано -> дзвінок кладеться, як раніше.
	// payload.wait_agent_schema_id
	WaitAgentSchemaId int `json:"wait_agent_schema_id"`

	MinAttempts      uint    `json:"min_attempts"`
	MaxAbandonedRate uint    `json:"max_abandoned_rate"`
	MaxAgentLine     uint    `json:"max_agent_line"`
	PlaybackSilence  uint    `json:"playback_silence"`
	AutoAnswerTone   *string `json:"auto_answer_tone"`
	transferAfter    string
}

type PredictCommunicationTimeout struct {
	TypeId  int    `json:"type_id"`
	Timeout uint16 `json:"timeout"`
}

func PredictCallQueueSettingsFromBytes(data []byte) PredictCallQueueSettings {
	var settings PredictCallQueueSettings
	json.Unmarshal(data, &settings)
	return settings
}

type PredictCallQueue struct {
	PredictCallQueueSettings
	CallingQueue
}

func NewPredictCallQueue(callQueue CallingQueue, settings PredictCallQueueSettings) QueueObject {
	if settings.MaxWaitTime == 0 {
		settings.MaxWaitTime = 30
	}

	settings.transferAfter = callQueue.GetVariable(model.CallVarTransferAfter)
	if settings.transferAfter != "" {
		callQueue.DelVariable(model.CallVarTransferAfter)
	}

	return &PredictCallQueue{
		CallingQueue:             callQueue,
		PredictCallQueueSettings: settings,
	}
}

func (queue *PredictCallQueue) DistributeAttempt(attempt *Attempt) *model.AppError {
	if attempt.resource == nil {
		return NewErrorResourceRequired(queue, attempt)
	}

	attempt.waitBetween = queue.WaitBetweenRetries
	attempt.maxAttempts = queue.MaxAttempts
	attempt.perNumbers = queue.PerNumbers

	go queue.runPark(attempt)

	return nil
}

func (queue *PredictCallQueue) runPark(attempt *Attempt) {
	if !queue.queueManager.DoDistributeSchema(&queue.BaseQueue, attempt) {
		queue.queueManager.LeavingMember(attempt)
		return
	}

	if queue.SequentialCommunications {
		queue.runParkSequential(attempt)
		return
	}

	retryCounter := 1
	var dst, callerIdNumber string
	var endpointVars map[string]string
	resourceIds := make([]int, 0, 0)
	var allowCall bool = true
	var flip *model.AttemptFlipResource
	lastExec := false

retry_:

	if allowCall {
		callerIdNumber = attempt.Display()
		dst, endpointVars = queue.memberEndpoint(attempt, callerIdNumber)
	} else {
		// error/REQUESTED_CHAN_UNAVAIL
		dst = "null"
		callerIdNumber = ""
		endpointVars = attempt.resource.Gateway().Variables()
	}

	attempt.Log("JOINED")

	callRequest := queue.memberCallRequest(attempt, dst, callerIdNumber)

	cleanup := func(err error) {
		attempt.Log(err.Error())
		// TODO
		queue.queueManager.SetAttemptAbandonedWithParams(attempt, queue.MaxAttempts, queue.WaitBetweenRetries, nil)
		queue.queueManager.LeavingMember(attempt)
	}

	if err := attempt.resource.Take(attempt.Cancel()); err != nil { // rps
		cleanup(err)
		return
	}

	callRequest.Variables = model.UnionStringMaps(
		callRequest.Variables,
		attempt.resource.Variables(),
		endpointVars,
	)

	attempt.Log("make member call")

	mCall, err := queue.queueManager.callManager.NewCall(callRequest)
	// mCall, err := queue.NewCallUseResource(callRequest, attempt.resource)
	if err != nil {
		cleanup(err)
		return
	}

	attempt.Log("make call")

	queue.setupMemberCall(attempt, mCall, callRequest, allowCall)

	attempt.memberChannel = mCall
	mCall.Invite()

	if queue.waitMemberAnswer(attempt, mCall) {
		return
	}

last_:

	if res, ok := attempt.AfterDistributeSchema(); ok {
		if res.Status == AttemptResultSuccess {
			queue.queueManager.SetAttemptSuccess(attempt, res.Variables)
		} else if res.Type == model.SchemaResultTypeRetry && retryCounter < maxRetryCount {
			resourceIds = append(resourceIds, attempt.resource.Id())
			flip, err = queue.queueManager.FlipAttemptResource(attempt, resourceIds)
			if err != nil {
				attempt.Log(fmt.Sprintf("retry %d, error: %s", retryCounter, err.Error()))
			}

			retryCounter++
			attempt.AddVariables(map[string]string{
				"cc_retry_count": fmt.Sprintf("%d", retryCounter),
			})

			if err != nil || flip.ResourceId == nil {
				if lastExec {
					queue.queueManager.SetAttemptAbandonedWithParams(attempt, attempt.maxAttempts, attempt.waitBetween, res.Variables)
				} else {
					lastExec = true
					attempt.AddVariables(map[string]string{
						"cc_retry_last": "true",
					})
					goto last_
				}
			} else {
				allowCall = flip.AllowCall != nil && *flip.AllowCall
				if allowCall && res.RetrySleep > 0 && res.RetrySleep < maxRetrySleep {
					sl := time.Millisecond * time.Duration(res.RetrySleep)
					attempt.Log(fmt.Sprintf("retry %d sleep %v", retryCounter, sl))
					c := time.NewTimer(sl)

					select {
					case <-c.C:
					case <-attempt.Context.Done():
						c.Stop()
					}
				}
				goto retry_
			}
		} else {
			queue.queueManager.SetAttemptAbandonedWithParams(attempt, attempt.maxAttempts, attempt.waitBetween, res.Variables)
		}

		queue.queueManager.LeavingMember(attempt)
	} else {
		queue.queueManager.SetAttemptAbandonedWithParams(attempt, queue.MaxAttempts, queue.WaitBetweenRetries, nil)
		queue.queueManager.LeavingMember(attempt)
	}
}

// memberEndpoint is the dial string and the variables of the member leg on the attempt resource:
// the SIP gateway, or for the [app] resource the IM contact (destination) resolved by the voip.Identity
// with the caller of the display number (IM contact of the [bot] or [webitel] user) ;
// a contact that can not be called is dialed as error/<cause> to finish the member call with that cause.
func (queue *PredictCallQueue) memberEndpoint(attempt *Attempt, callerIdNumber string) (string, map[string]string) {
	if !attempt.resource.IsApp() {
		gw := attempt.resource.Gateway()
		return gw.Endpoint(attempt.Destination()), gw.Variables()
	}

	contact, err := queue.queueManager.app.IMClient().GetVoipContact(attempt.Context, queue.DomainId(), attempt.Destination(), callerIdNumber, attempt.resource.AppId())
	switch {
	case err != nil:
		attempt.Log("resolve im contact " + attempt.Destination() + ": " + err.Error())
		return "error/DESTINATION_OUT_OF_ORDER", nil
	case contact == nil:
		attempt.Log("im contact " + attempt.Destination() + " not found")
		return "error/UNALLOCATED_NUMBER", nil
	case contact.HangupCause != "":
		attempt.Log("im contact " + attempt.Destination() + " declined: " + contact.HangupCause + " (" + contact.Decline + ")")
		return "error/" + contact.HangupCause, nil
	}

	vars := map[string]string{
		"sip_h_X-Webitel-Direction": "internal",
		"sip_h_X-Webitel-Domain-Id": fmt.Sprintf("%d", queue.DomainId()),
		// From host: the IM contacts realm, not the media server address
		"sip_invite_domain": contact.Realm,
	}
	for k, v := range contact.Variables {
		vars[k] = v
	}

	return contact.Endpoint(), vars
}

// originateTimeout is the time to wait for the member to answer the current
// communication: the timeout of its type when the queue sets one, otherwise
// the queue's originate timeout.
func (queue *PredictCallQueue) originateTimeout(attempt *Attempt) uint16 {
	typeId := attempt.communication.Type.Id
	for _, v := range queue.CommunicationTimeouts {
		if v.TypeId == typeId && v.Timeout > 0 {
			return v.Timeout
		}
	}

	return queue.OriginateTimeout
}

// memberCallRequest builds the request for the member leg of the attempt's current communication.
func (queue *PredictCallQueue) memberCallRequest(attempt *Attempt, dst, callerIdNumber string) *model.CallRequest {
	callRequest := &model.CallRequest{
		Id:                attempt.MemberCallId(),
		Endpoints:         []string{dst},
		CallerNumber:      attempt.Destination(),
		CallerName:        attempt.Name(),
		Timeout:           queue.originateTimeout(attempt),
		Destination:       attempt.Destination(),
		OriginationNumber: callerIdNumber,
		Variables: model.UnionStringMaps(
			queue.Variables(),
			attempt.ExportVariables(),
			map[string]string{
				model.CallVariableDomainName: queue.Domain(),
				model.CallVariableDomainId:   fmt.Sprintf("%v", queue.DomainId()),
				model.CallVariableGatewayId:  fmt.Sprintf("%v", attempt.resource.Gateway().Id),

				"hangup_after_bridge":    "true",
				"ignore_display_updates": "true",
				"ignore_early_media":     "true", // ???
				//"absolute_codec_string":  "pcmu,pcma",

				"sip_h_X-Webitel-Display-Direction": "outbound",
				"sip_h_X-Webitel-Origin":            "request",
				"wbt_destination":                   attempt.Destination(),
				"wbt_from_id":                       fmt.Sprintf("%v", attempt.resource.Gateway().Id), // FIXME gateway id ?
				"wbt_from_number":                   callerIdNumber,
				//"wbt_from_name":                     attempt.resource.Gateway().Name,
				"wbt_from_type": "gateway",

				"wbt_to_name":   attempt.Name(),
				"wbt_to_type":   "member",
				"wbt_to_number": attempt.Destination(),

				"effective_caller_id_number": callerIdNumber,
				//"effective_caller_id_name":   attempt.resource.Name(),

				"effective_callee_id_name":   attempt.Name(),
				"effective_callee_id_number": attempt.Destination(),

				//"origination_caller_id_name":   attempt.resource.Name(),
				"origination_caller_id_number": callerIdNumber,
				"origination_callee_id_name":   attempt.Name(),
				"origination_callee_id_number": attempt.Destination(),

				model.QUEUE_ID_FIELD:        fmt.Sprintf("%d", queue.Id()),
				model.QUEUE_NAME_FIELD:      queue.Name(),
				model.QUEUE_TYPE_NAME_FIELD: queue.TypeName(),

				model.QUEUE_SIDE_FIELD:        model.QUEUE_SIDE_MEMBER,
				model.QUEUE_ATTEMPT_ID_FIELD:  fmt.Sprintf("%d", attempt.Id()),
				model.QUEUE_RESOURCE_ID_FIELD: fmt.Sprintf("%d", attempt.resource.Id()),
			},
		),
		Applications: make([]*model.CallRequestApplication, 0, 2),
	}

	if attempt.resource.IsApp() {
		// no gateway: the member is the IM contact
		delete(callRequest.Variables, model.CallVariableGatewayId)
		delete(callRequest.Variables, "wbt_from_id")
	}

	memberId := attempt.MemberId()
	// TODO delete member after reserved
	if memberId != nil {
		callRequest.Variables[model.QUEUE_MEMBER_ID_FIELD] = fmt.Sprintf("%v", *memberId)
		callRequest.Variables["wbt_to_id"] = callRequest.Variables[model.QUEUE_MEMBER_ID_FIELD]
	}

	return callRequest
}

// setupMemberCall sets recording, AMD and the applications of the member leg before it is invited.
func (queue *PredictCallQueue) setupMemberCall(attempt *Attempt, mCall call_manager.Call, callRequest *model.CallRequest, allowCall bool) {
	if allowCall {

		if queue.Recordings {
			queue.SetRecordings(mCall, queue.RecordAll, queue.RecordMono)
		} else if queue.RecordAllCalls() {
			queue.SetRecordings(mCall, false, false)
		}

		if !queue.SetAmdCall(callRequest, queue.Amd, "park") {
			callRequest.Applications = append(callRequest.Applications, &model.CallRequestApplication{
				AppName: "park",
			})
		}

		if attempt.communication.Dtmf != nil {
			callRequest.SetAutoDtmf(*attempt.communication.Dtmf)
		}
	} else {
		callRequest.Applications = []*model.CallRequestApplication{
			{
				AppName: "hangup",
				Args:    "REQUESTED_CHAN_UNAVAIL",
			},
		}
	}
}

// waitMemberAnswer waits for the invited member leg. When a person answers,
// the call is handed to the agents and true is returned; the attempt is then
// owned by runOfferingAgents. false means the leg hung up without a person answering.
func (queue *PredictCallQueue) waitMemberAnswer(attempt *Attempt, mCall call_manager.Call) bool {
	calling := true

	for calling {
		select {
		case <-attempt.Cancel():
			mCall.Hangup(model.CALL_HANGUP_ORIGINATOR_CANCEL, false, nil) // TODO
			mCall.WaitForHangup()

		case state := <-mCall.State():
			switch state {
			case call_manager.CALL_STATE_ACCEPT, call_manager.CALL_STATE_DETECT_AMD:
				if queue.hasProcessAmd(mCall, state, queue.Amd) {
					continue
				}

				if queue.HasRingtone() {
					mCall.ParkPlaybackFile(queue.domainId, queue.Ringtone(), "aleg")
				}

				queue.CallCheckResourceError(attempt.resource, mCall)
				queue.runOfferingAgents(attempt, mCall)
				return true
			}
		case <-mCall.HangupChan():
			calling = false
		}
	}
	queue.CallCheckResourceError(attempt.resource, mCall)

	return false
}

// startWaitAgentSchema moves the answered member, for whom no agent became
// free within max_wait_time, into the queue's wait_agent_schema_id instead of
// hanging up. true means the schema was started.
func (queue *PredictCallQueue) startWaitAgentSchema(attempt *Attempt, mCall call_manager.Call, waitStart time.Time) bool {
	if queue.WaitAgentSchemaId <= 0 || mCall.HangupAt() != 0 {
		return false
	}

	vars := map[string]string{
		"cc_flow_reason":            "no_agent_timeout",
		"cc_wait_time":              fmt.Sprintf("%d", int(time.Since(waitStart).Seconds())),
		"cc_communication_type":     fmt.Sprintf("%d", attempt.communication.Type.Id),
		"cc_communication_priority": fmt.Sprintf("%d", attempt.communication.Priority),
	}

	destination := attempt.Destination()
	if destination == "" {
		destination = fmt.Sprintf("%d", queue.WaitAgentSchemaId)
	}

	if err := mCall.BlindTransferSchema(destination, queue.WaitAgentSchemaId, vars); err != nil {
		attempt.Log(fmt.Sprintf("wait agent schema %d error: %s", queue.WaitAgentSchemaId, err.Error()))
		return false
	}

	attempt.Log(fmt.Sprintf("no agent within %d sec, member moved to schema %d", queue.MaxWaitTime, queue.WaitAgentSchemaId))
	return true
}

func (queue *PredictCallQueue) runOfferingAgents(attempt *Attempt, mCall call_manager.Call) {
	var team *agentTeam
	var agent agent_manager.AgentObject
	var agentCall call_manager.Call

	var err *model.AppError

	predictAgentId := 0
	if attempt.agent != nil {
		predictAgentId = attempt.agent.Id()
	}

	// Підписка і стан мають бути виставлені ДО оновлення в БД: з моменту коміту
	// спроба вже видима для ReservedForAttemptByNode (опит кожні 400 мс), і якщо
	// диспетчер встигне раніше, DistributeAgent відсіє агента перевіркою стану,
	// а Emit не знайде слухача. В обох випадках подія губиться мовчки.
	ags := attempt.On(AttemptHookDistributeAgent)
	attempt.SetState(model.MemberStateWaitAgent)

	attempt.Log("answer & wait agent")
	if err = queue.queueManager.AnswerPredictAndFindAgent(attempt.Id(), queue.HoldReservedAgent); err != nil {
		attempt.LogIfError(err)
		time.Sleep(time.Second * 3)
		return
	}

	attempts := 0
	waitStart := time.Now()
	schemaStarted := false

	calling := mCall.HangupAt() == 0

	// TODO
	timeout := time.NewTimer(time.Second * time.Duration(queue.MaxWaitTime))

	for calling {
		select {
		case <-attempt.Cancel():
			mCall.Hangup(model.CALL_HANGUP_ORIGINATOR_CANCEL, false, nil) // TODO
			mCall.WaitForHangup()
		case <-timeout.C:
			calling = false
			attempt.Log("timeout")
			if queue.startWaitAgentSchema(attempt, mCall, waitStart) {
				schemaStarted = true
				break
			}
			mCall.Hangup(model.CALL_HANGUP_ORIGINATOR_CANCEL, false, nil) // TODO
			mCall.WaitForHangup()
		case <-attempt.Context.Done():
			calling = false
			attempt.Log("context done")
			mCall.Hangup(model.CALL_HANGUP_ORIGINATOR_CANCEL, false, nil) // TODO
			mCall.WaitForHangup()
		case c := <-mCall.State():
			attempt.Log(fmt.Sprintf("change call state to %s", c.String()))
			if c == call_manager.CALL_STATE_HANGUP {
				calling = false
				break
			} else if c == call_manager.CALL_STATE_BRIDGE {
				timeout.Stop()
			}

		case <-ags:
			agent = attempt.Agent()
			team, err = queue.GetTeam(attempt)
			if err != nil {
				attempt.LogIfError(err)
				time.Sleep(time.Second * 3)
				return
			}

			attempt.Log(fmt.Sprintf("distribute agent %s [%d]", agent.Name(), agent.Id()))

			attempts++
			if mCall.HangupCause() != "" {
				attempt.Log(fmt.Sprintf("agent %s LOSE_RACE", agent.Name()))
				calling = false
				break
			}

			var apps []*model.CallRequestApplication

			apps = append(apps, &model.CallRequestApplication{
				AppName: "park",
				Args:    "",
			})

			cr := queue.AgentCallRequest(agent, team, attempt, Caller{
				Number: attempt.Destination(),
				Name:   attempt.Name(),
			}, apps)

			cr.Variables["wbt_parent_id"] = mCall.Id()
			cr.CheckParentId = mCall.Id()

			cr.SetReturnRingReady(true)

			agentCall = mCall.NewCall(cr)
			attempt.agentChannel = agentCall

			team.Distribute(queue, agent, NewDistributeEvent(attempt, agent.UserId(), queue, agent, queue.Processing(), mCall, agentCall, team.CallTimeout()))
			agentCall.Invite()

			attempt.Log(fmt.Sprintf("call [%s] && agent [%s]", mCall.Id(), agentCall.Id()))

		top:
			for agentCall.HangupCause() == "" && (mCall.HangupCause() == "") {
				select {
				case <-attempt.Cancel():
					mCall.Hangup(model.CALL_HANGUP_ORIGINATOR_CANCEL, false, nil) // TODO
					mCall.WaitForHangup()

				case state := <-agentCall.State():
					attempt.Log(fmt.Sprintf("agent call state %d", state))
					switch state {
					case call_manager.CALL_STATE_RINGING:
						team.Offering(attempt, agent, agentCall, mCall)

					case call_manager.CALL_STATE_ACCEPT:
						start := time.Now()
						if queue.bridgeSleep > 0 {
							time.Sleep(queue.bridgeSleep)
						}

						if err = agentCall.Bridge(mCall); err != nil {
							if agentCall.HangupAt() == 0 {
								agentCall.Hangup(model.CALL_HANGUP_LOSE_RACE, false, nil)
							}
							attempt.LogIfError(err)
						} else {
							if queue.AllowGreetingAgent && agent.GreetingMedia() != nil {
								mCall.BroadcastPlaybackFile(agent.DomainId(), agent.GreetingMedia(), "both")
							} else if queue.AutoAnswer() {
								agentCall.BroadcastTone(queue.AutoAnswerTone, "aleg")
							}

							if queue.transferAfter != "" {
								mCall.SerVariables(map[string]string{
									model.CallVarTransferAfter: queue.transferAfter,
									"hangup_after_bridge":      "false",
								})
							}
						}
						attempt.Log(fmt.Sprintf("bridge duration %s", time.Since(start)))

					case call_manager.CALL_STATE_HANGUP:
						if agentCall.TransferTo() != nil && agentCall.TransferToAgentId() != nil && agentCall.TransferFromAttemptId() != nil {
							attempt.Log("receive transfer")
							if nc, err := queue.GetTransferredCall(*agentCall.TransferTo()); err != nil {
								attempt.LogIfError(err)
							} else {
								if nc.HangupAt() == 0 {
									if newA, err := queue.queueManager.TransferFrom(team, attempt, *agentCall.TransferFromAttemptId(), *agentCall.TransferToAgentId(), *agentCall.TransferTo(), nc); err == nil {
										agent = newA
										attempt.Log(fmt.Sprintf("transfer call from [%s] to [%s] AGENT_ID = %s {%d, %d}", agentCall.Id(), nc.Id(), newA.Name(), attempt.Id(), *agentCall.TransferFromAttemptId()))
										// transferred = true
									} else {
										attempt.LogIfError(err)
									}

									agentCall = nc
									goto top
								}
							}
						}
						break top
					}
				case s := <-mCall.State():
					switch s {
					case call_manager.CALL_STATE_BRIDGE:
						timeout.Stop()
						team.Bridged(attempt, agent)
					case call_manager.CALL_STATE_HANGUP:
						attempt.Log(fmt.Sprintf("call hangup %s", mCall.Id()))

						if agentCall.HangupAt() != 0 {
							attempt.log.Debug(
								"agent call already hung up",
								wlog.String("node_name", agentCall.NodeName()),
								wlog.String("call_id", agentCall.Id()),
							)

							break top
						}

						cause := agentHangupCause(mCall.BridgeAt() > 0)

						if err := agentCall.Hangup(cause, false, nil); err != nil {
							agentCall.Log().Error("hangup", wlog.Err(err), wlog.String("node_name", agentCall.NodeName()))
						}

						agentCall.WaitForHangup()

						attempt.log.Debug("agent call receive hangup", wlog.String("node_name", agentCall.NodeName()), wlog.String("call_id", agentCall.Id()))

						break top
					}
				}
			}

			// todo
			if attempt.BridgedAt() == 0 && agentCall.HangupAt() == 0 {
				attempt.Log("agent call is active")
				agentCall.Hangup(model.CALL_HANGUP_ORIGINATOR_CANCEL, false, nil)
			}

			if agentCall.BridgeAt() == 0 {
				if agentCall.ShouldMarkAsMissed() {
					team.MissedAgentAndWaitingAttempt(attempt, agent)
				} else {
					team.WaitingAgentAndWaitingAttempt(attempt, agent)
				}

				attempt.SetState(model.MemberStateWaitAgent)
				if agentCall != nil && agentCall.HangupAt() == 0 {
					// TODO WaitForHangup
					// panic(agentCall.Id())
				}
				agent = nil
				agentCall = nil
				team = nil
			}
			// DEV-5906 agent blind transfer to inbound queue and ResetBridge
			calling = mCall.HangupAt() == 0 && mCall.BridgeAt() == 0 && agent == nil
		}
	}

	if agentCall != nil && agentCall.HangupAt() == 0 {
		attempt.Log(fmt.Sprintf("agent call %s no hangup", agentCall.Id()))
	}

	if !schemaStarted && mCall.HangupCause() == "" && (agentCall == nil || !agentCall.Transferred()) {
		// TODO
		select {
		case <-mCall.HangupChan():
			break
		case <-time.After(time.Second):
			break
		}
	}

	if agentCall != nil && agentCall.BridgeAt() > 0 {
		team.Reporting(queue, attempt, agent, agentCall.ReportingAt() > 0, agentCall.Transferred())
	} else {
		queue.queueManager.LosePredictAgent(predictAgentId)

		if schemaStarted {
			// the member is in the wait agent schema now: the attempt is done, whatever the schema does
			queue.queueManager.SetAttemptSuccess(attempt, nil)
			queue.queueManager.LeavingMember(attempt)
		} else if !queue.queueManager.SendAfterDistributeSchema(attempt) {
			if queue.RetryAbandoned {
				queue.queueManager.SetAttemptAbandonedWithParams(attempt, queue.MaxAttempts, queue.WaitBetweenRetries, nil)
				queue.queueManager.LeavingMember(attempt)
			} else {
				queue.queueManager.Abandoned(attempt)
			}
		}
	}

	go func() {
		attempt.Off("*")
	}()
}
