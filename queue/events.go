package queue

import (
	"encoding/json"

	flow "github.com/webitel/flow_manager/pkg/processing"
	"github.com/webitel/wlog"

	"github.com/webitel/call_center/agent_manager"
	"github.com/webitel/call_center/model"
)

type Channel interface {
	Id() string
	Stats() map[string]string
	Answered() bool
}

type ChannelEvent struct {
	AttemptId *int64  `json:"attempt_id,omitempty"` // TODO channel_id ?
	Channel   string  `json:"channel"`
	Status    string  `json:"status"`
	Timestamp int64   `json:"timestamp"`
	Error     *string `json:"error,omitempty"`
}

// TODO refactoring call event to CC
type Distribute struct {
	AppId             string                    `json:"app_id"`
	Channel           string                    `json:"channel"`
	QueueId           int                       `json:"queue_id"`
	QueueName         string                    `json:"queue_name"`
	QueueMaxWaitTime  *int                      `json:"queue_max_wait_time,omitempty"`
	MemberId          *int64                    `json:"member_id"`
	MemberName        *string                   `json:"member_name" redact:"pii"`
	MemberJoinedAt    int64                     `json:"member_joined_at"`
	AgentId           *int                      `json:"agent_id"`
	MemberChannelId   *string                   `json:"member_channel_id"`
	AgentChannelId    *string                   `json:"agent_channel_id"`
	Communication     model.MemberCommunication `json:"communication"`
	Variables         map[string]string         `json:"variables" redact:"pii"`
	HasReporting      bool                      `json:"has_reporting"`
	HasForm           bool                      `json:"has_form,omitempty"`
	Autosave          bool                      `json:"autosave,omitempty"`
	TeamAcceptTimeout uint16                    `json:"team_accept_timeout"`
}

type Offering struct {
	MemberChannelId *string `json:"member_channel_id"`
	AgentChannelId  *string `json:"agent_channel_id"`
	AutoAnswer      any     `json:"auto_answer"`
}

type Missed struct {
	Timeout int64 `json:"timeout"`
}

type Processing struct {
	Autosave               bool                    `json:"autosave"`
	Timeout                int64                   `json:"timeout"`
	Sec                    uint32                  `json:"sec"`
	RenewalSec             uint32                  `json:"renewal_sec"`
	ProcessingProlongation *ProcessingProlongation `json:"processing_prolongation"`
}

type ProcessingProlongation struct {
	RemainingProlongations uint32 `json:"remaining_prolongations"`
	ProlongationSec        uint32 `json:"prolongation_sec"`
}

func NewProcessingProlongation(remainingProlongations, prolongationSec uint32) *ProcessingProlongation {
	return &ProcessingProlongation{
		RemainingProlongations: remainingProlongations,
		ProlongationSec:        prolongationSec,
	}
}

type DistributeEvent struct {
	ChannelEvent
	Distribute Distribute `json:"distribute"`
}

type TransferEvent struct {
	ChannelEvent
	Form        *flow.FormElem `json:"form" redact:"pii"`
	ToAttemptId int64          `json:"to_attempt_id"`
	Distribute  Distribute     `json:"distribute"`
}

type OfferingEvent struct {
	ChannelEvent
	Offering Offering `json:"offering"`
}

type AnsweredEvent struct {
	ChannelEvent
}

type BridgedEvent struct {
	ChannelEvent
	Form *flow.FormElem `json:"form,omitempty" redact:"pii"`
}

type NextFormEvent struct {
	ChannelEvent
	Form *flow.FormElem `json:"form,omitempty" redact:"pii"`
}

type ProcessingEvent struct {
	ChannelEvent
	Processing Processing `json:"processing"`
}

type WrapTime struct {
	Timeout int64 `json:"timeout"`
}

type MissedEvent struct {
	ChannelEvent
	Missed Missed `json:"missed"`
}

type WrapTimeEvent struct {
	ChannelEvent
	WrapTime WrapTime `json:"wrap_time"`
}

type WaitingChannelEvent struct {
	ChannelEvent
}

func MaxWaitTimeFromQueue(q QueueObject) int {
	switch r := q.(type) {
	case *InboundChatQueue:
		return int(r.settings.MaxWaitTime)
	case *InboundIMQueue:
		return int(r.settings.MaxWaitTime)
	case *InboundQueue:
		return r.props.MaxWaitTime
	case *PredictCallQueue:
		return int(r.MaxWaitTime)
	default:
		return 0
	}
}

func NewDistributeEvent(
	a *Attempt,
	userId int64,
	queue QueueObject,
	agent agent_manager.AgentObject,
	hasReporting bool,
	mChannel, aChannel Channel,
	teamAcceptTimeout uint16,
) model.Event {
	e := DistributeEvent{
		ChannelEvent: ChannelEvent{
			Timestamp: model.GetMillis(), // todo from attempt!
			Channel:   a.channel,
			AttemptId: model.NewInt64(a.Id()),
			Status:    model.ChannelStateDistribute,
		},
		Distribute: Distribute{
			AppId:             queue.AppId(),
			Communication:     a.communication,
			Channel:           queue.Channel(),
			QueueId:           queue.Id(),
			QueueName:         queue.Name(),
			MemberId:          a.MemberId(),
			MemberName:        a.MemberName(),
			MemberJoinedAt:    a.JoinedAt(),
			HasReporting:      hasReporting && !a.processTransfer,
			HasForm:           queue.HasForm(),
			Autosave:          queue.ProcessingAutosave(),
			TeamAcceptTimeout: teamAcceptTimeout,
		},
	}

	// todo: send all channel variables ?
	if queue.TypeName() == "progressive" {
		e.Distribute.Variables = a.ExportSchemaVariables()
	} else if a.channel == model.QueueChannelTask || a.channel == model.QueueChannelIM {
		e.Distribute.Variables = model.UnionStringMaps(
			a.ExportVariables(),
			queue.Variables(),
		)
	}

	if agent != nil {
		e.Distribute.AgentId = model.NewInt(agent.Id())
	}

	if mChannel != nil {
		e.Distribute.MemberChannelId = model.NewString(mChannel.Id())
	}

	if aChannel != nil {
		e.Distribute.AgentChannelId = model.NewString(aChannel.Id())
	}

	if mwt := MaxWaitTimeFromQueue(queue); mwt != 0 {
		e.Distribute.QueueMaxWaitTime = &mwt
	}

	return model.NewEvent("channel", userId, e)
}

func NewTransferEvent(a *Attempt, attemptId, userId int64, queue QueueObject, agent agent_manager.AgentObject, r bool, mChannel, aChannel Channel) model.Event {
	e := TransferEvent{
		ChannelEvent: ChannelEvent{
			Timestamp: model.GetMillis(), // todo from attempt!
			Channel:   a.channel,
			AttemptId: model.NewInt64(a.Id()),
			Status:    model.ChannelTransfer,
		},
		ToAttemptId: attemptId,
		Distribute: Distribute{
			AppId:          queue.AppId(),
			Communication:  a.communication,
			Channel:        queue.Channel(),
			QueueId:        queue.Id(),
			QueueName:      queue.Name(),
			MemberId:       a.MemberId(),
			HasReporting:   r,
			MemberJoinedAt: a.JoinedAt(),
		},
	}

	if a.processingForm != nil {
		if err := json.Unmarshal(a.processingForm.Form(), &e.Form); err != nil {
			a.log.Error(err.Error(), wlog.Err(err))
		} else {
			e.Distribute.HasForm = true
		}
	}

	// todo: send all channel variables ?
	if a.channel == model.QueueChannelTask ||
		queue.TypeName() == "progressive" ||
		a.channel == model.QueueChannelIM {
		e.Distribute.Variables = a.ExportSchemaVariables()
	}

	if agent != nil {
		e.Distribute.AgentId = model.NewInt(agent.Id())
	}

	if mChannel != nil {
		e.Distribute.MemberChannelId = model.NewString(mChannel.Id())
	}

	if aChannel != nil {
		e.Distribute.AgentChannelId = model.NewString(aChannel.Id())
	}

	if mwt := MaxWaitTimeFromQueue(queue); mwt > 0 {
		e.Distribute.QueueMaxWaitTime = &mwt
	}

	return model.NewEvent("channel", userId, e)
}

func NewOfferingEvent(a *Attempt, userId, timestamp int64, aChannel, mChannel Channel) model.Event {
	e := OfferingEvent{
		ChannelEvent: ChannelEvent{
			Channel:   a.channel,
			AttemptId: model.NewInt64(a.Id()),
			Timestamp: timestamp,
			Status:    model.ChannelStateOffering,
		},
		Offering: Offering{
			MemberChannelId: nil,
			AgentChannelId:  nil,
		},
	}

	if mChannel != nil {
		e.Offering.MemberChannelId = model.NewString(mChannel.Id())
	}

	if aChannel != nil {
		e.Offering.AgentChannelId = model.NewString(aChannel.Id())
	}

	if a.queue != nil {
		e.Offering.AutoAnswer = a.queue.AutoAnswerValue()
	}

	return model.NewEvent("channel", userId, e)
}

func NewAnsweredEvent(a *Attempt, userId, timestamp int64) model.Event {
	e := AnsweredEvent{
		ChannelEvent: ChannelEvent{
			Timestamp: timestamp,
			Channel:   a.channel,
			AttemptId: model.NewInt64(a.Id()),
			Status:    model.ChannelStateAnswered,
		},
	}

	return model.NewEvent("channel", userId, e)
}

func NewBridgedEventEvent(a *Attempt, userId, timestamp int64) model.Event {
	e := BridgedEvent{
		ChannelEvent: ChannelEvent{
			Channel:   a.channel,
			AttemptId: model.NewInt64(a.Id()),
			Status:    model.ChannelStateBridged,
			Timestamp: timestamp,
		},
	}

	f := a.processingForm // mutex
	if f != nil {
		data := f.Form()
		if data != nil {
			json.Unmarshal(data, &e.Form)
		}
	}

	return model.NewEvent("channel", userId, e)
}

func NewNextFormEvent(a *Attempt, userId int64) model.Event {
	e := BridgedEvent{
		ChannelEvent: ChannelEvent{
			Channel:   a.channel,
			AttemptId: model.NewInt64(a.Id()),
			Status:    model.ChannelStateNextForm,
			Timestamp: model.GetMillis(),
		},
	}

	if a.processingForm != nil {
		json.Unmarshal(a.processingForm.Form(), &e.Form)
	}

	return model.NewEvent("channel", userId, e)
}

func NewProcessingEventEvent(a *Attempt, userId, timestamp int64, deadlineSec, renewal uint32, prolongation *ProcessingProlongation, autosave bool) model.Event {
	e := ProcessingEvent{
		Processing: Processing{
			Timeout:                timestamp + (int64(deadlineSec) * 1000),
			Sec:                    deadlineSec,
			RenewalSec:             renewal,
			ProcessingProlongation: prolongation,
			Autosave:               autosave,
		},
		ChannelEvent: ChannelEvent{
			Timestamp: timestamp,
			Channel:   a.channel,
			AttemptId: model.NewInt64(a.Id()),
			Status:    model.ChannelStateProcessing,
		},
	}

	return model.NewEvent("channel", userId, e)
}

func NewRenewalProcessingEvent(
	attId, userId int64,
	channel string,
	timeout, timestamp int64,
	renewal uint32,
	prolongation *ProcessingProlongation,
	autosave bool,
) model.Event {
	e := ProcessingEvent{
		Processing: Processing{
			Timeout:                timeout,
			RenewalSec:             renewal,
			Sec:                    uint32((timeout - timestamp) / 1000),
			ProcessingProlongation: prolongation,
			Autosave:               autosave,
		},
		ChannelEvent: ChannelEvent{
			Timestamp: timestamp,
			Channel:   channel,
			AttemptId: model.NewInt64(attId),
			Status:    model.ChannelStateProcessing,
		},
	}

	return model.NewEvent("channel", userId, e)
}

func NewMissedEventEvent(a *Attempt, userId, timestamp, timeout int64, err error) model.Event {
	e := MissedEvent{
		Missed: Missed{
			Timeout: timeout,
		},
		ChannelEvent: ChannelEvent{
			Channel:   a.channel,
			AttemptId: model.NewInt64(a.Id()),
			Timestamp: timestamp,
			Status:    model.ChannelStateMissed,
		},
	}

	if err != nil {
		errStr := err.Error()
		e.ChannelEvent.Error = &errStr
	}

	return model.NewEvent("channel", userId, e)
}

func NewWrapTimeEventEvent(channel string, attemptId *int64, userId, timestamp, timeout int64) model.Event {
	e := WrapTimeEvent{
		WrapTime: WrapTime{
			Timeout: timeout,
		},
		ChannelEvent: ChannelEvent{
			Timestamp: timestamp,
			Channel:   channel,
			AttemptId: attemptId,
			Status:    model.ChannelStateWrapTime,
		},
	}

	return model.NewEvent("channel", userId, e)
}

func NewWaitingChannelEvent(channel string, userId int64, attemptId *int64, timestamp int64) model.Event {
	e := WaitingChannelEvent{
		ChannelEvent: ChannelEvent{
			Channel:   channel,
			Timestamp: timestamp,
			AttemptId: attemptId,
			Status:    model.ChannelStateWaiting,
		},
	}

	return model.NewEvent("channel", userId, e)
}
