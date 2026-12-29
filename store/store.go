package store

import (
	"context"
	"time"

	"github.com/webitel/engine/pkg/discovery"

	"github.com/webitel/call_center/model"
)

type Store interface {
	Cluster() ClusterStore
	Queue() QueueStore
	Member() MemberStore
	OutboundResource() OutboundResourceStore
	Agent() AgentStore
	Team() TeamStore
	Gateway() GatewayStore
	Call() CallStore
	Statistic() StatisticStore
	Trigger() TriggerStore
}

type CallStore interface {
	Get(id string) (*model.Call, *model.AppError)
}

type ClusterStore interface {
	CreateOrUpdate(nodeId string) (*discovery.ClusterData, error)
	// UpdateUpdatedTime(nodeId string) (*discovery.ClusterData, error)
	UpdateClusterInfo(nodeId string, started bool) (*discovery.ClusterData, error)
}

type OutboundResourceStore interface {
	GetById(id int64) (*model.OutboundResource, *model.AppError)
	SetError(id, queueId int64, errorId string, strategy model.OutboundResourceUnReserveStrategy) (*model.OutboundResourceErrorResult, *model.AppError)
	SetSuccessivelyErrorsById(id int64, successivelyErrors uint16) *model.AppError
}

type QueueStore interface {
	GetById(id int64) (*model.Queue, *model.AppError)
	UserIds(queueId, skipAgentId int) (model.Int64Array, *model.AppError)
	RecordAllCalls(domainID int64) (bool, *model.AppError)
}

type MemberStore interface {
	ReserveMembersByNode(nodeId string, enableOmnichannel bool, emailQueueBatch int) (int64, *model.AppError)
	UnReserveMembersByNode(nodeId, cause string) (int64, *model.AppError)

	GetActiveMembersAttempt(nodeId string) ([]*model.MemberAttempt, *model.AppError)

	DistributeChatToQueue(node string, queueId int64, convId string, vars map[string]string, bucketId *int32, priority int, stickyAgentId *int, extraChatCount bool) (*model.InboundChatQueue, *model.AppError)
	DistributeIMToQueue(node string, queueId int64, convId string, dest []byte, vars map[string]string, bucketId *int32, priority int, stickyAgentId *int) (*model.InboundIMQueue, *model.AppError)
	DistributeIMToAgent(node string, queueId int64, agentId int, threadId string, dest []byte, vars map[string]string, bucketId *int32) (*model.InboundIMQueue, *model.AppError)
	AttemptWeight(id int64) (int, *model.AppError)
	DistributeDirect(node string, memberId int64, communicationId, agentId int) (*model.MemberAttempt, *model.AppError)
	DistributeCallToQueue(node string, queueId int64, callId string, vars map[string]string, bucketId *int32, priority int, stickyAgentId *int) (*model.InboundCallQueue, *model.AppError)
	DistributeCallToQueueCancel(id int64) *model.AppError
	DistributeCallToAgent(node, callId string, vars map[string]string, agentId int32, force bool, params *model.QueueDumpParams) (*model.InboundCallAgent, *model.AppError)
	DistributeTaskToAgent(node string, domainId int64, agentId int32, dest []byte, vars map[string]string, force bool, params *model.QueueDumpParams) (*model.TaskToAgent, *model.AppError)
	DistributeOutboundCall(node, callId string, vars map[string]string, userId int64, params *model.QueueDumpParams) (*model.InboundCallAgent, *model.AppError)
	// DistributeEmailToQueue puts an email-service Thread into an Inbound Email Queue.
	DistributeEmailToQueue(ctx context.Context, in model.EmailJoin, lockTimeout time.Duration) (*model.EmailJoinAttempt, *model.AppError)
	// EmailLifecycleWatch runs one lifecycle watcher cycle of due Email deadlines in its own transaction.
	EmailLifecycleWatch(ctx context.Context, batch int, maxDuration, lockTimeout, statementTimeout time.Duration) (*model.EmailLifecycleResult, *model.AppError)
	// EmailAttemptCommand runs one Email attempt command in its own transaction under lockTimeout.
	EmailAttemptCommand(ctx context.Context, cmd model.EmailAttemptCommand, lockTimeout time.Duration) (*model.EmailAttemptResult, *model.AppError)
	// EmailAttemptTransfer runs one Email Transfer in its own transaction under lockTimeout.
	EmailAttemptTransfer(ctx context.Context, cmd model.EmailAttemptTransferCommand, lockTimeout time.Duration) (*model.EmailAttemptTransferResult, *model.AppError)
	// EmailWakeUp wakes the active attempt of a Thread once per inbound Email event.
	EmailWakeUp(ctx context.Context, in model.EmailWakeUp, lockTimeout time.Duration) (*model.EmailWakeUpResult, *model.AppError)
	// IsEmailAttempt tells whether an active attempt of the domain is an Email one.
	IsEmailAttempt(ctx context.Context, domainId, attemptId int64) (bool, *model.AppError)
	// EmailOutboxClaim leases ready rows of cc_email_attempt_outbox to the snapshot publisher owner.
	EmailOutboxClaim(ctx context.Context, owner string, batch int, lease time.Duration) ([]*model.EmailOutboxRow, *model.AppError)
	// EmailOutboxPublished marks leased rows published after the broker confirmed them and returns how
	// many it marked; rows owner no longer holds are not.
	EmailOutboxPublished(ctx context.Context, owner string, sequences []int64) (int64, *model.AppError)
	// EmailOutboxRelease gives leased rows back for a retry at next.
	EmailOutboxRelease(ctx context.Context, owner string, sequences []int64, next time.Time, reason string, failed bool) *model.AppError
	// EmailOutboxCleanup deletes published rows without a command older than before.
	EmailOutboxCleanup(ctx context.Context, before time.Time, limit int) (int64, *model.AppError)
	// EmailOutboxCommandCleanup deletes published rows of commands older than before; a repeat after it is not answered.
	EmailOutboxCommandCleanup(ctx context.Context, before time.Time, limit int) (int64, *model.AppError)
	// EmailOutboxBacklog counts unpublished rows.
	EmailOutboxBacklog(ctx context.Context) (*model.EmailOutboxBacklog, *model.AppError)

	/*
		Flow control
	*/
	SetBarred(id int64, blockAllNumbers bool) *model.AppError
	CancelAgentAttempt(id int64, agentHoldTime int) (*model.MissedAgent, *model.AppError)
	SetDistributeCancel(id int64, description string, nextDistributeSec uint32, stop bool, vars map[string]string) *model.AppError

	SetAttemptFindAgent(id int64) *model.AppError
	AnswerPredictAndFindAgent(id int64, holdAgent bool) *model.AppError

	SetAttemptOffering(attemptId int64, agentId *int, agentCallId, memberCallId, destination, display *string) (int64, *model.AppError)
	SetAttemptBridged(attemptId int64) (int64, *model.AppError)
	SetAttemptReporting(attemptId int64, deadlineSec uint32) (int64, *model.AppError)
	SchemaResult(attemptId int64, callback *model.AttemptCallback, maxAttempts uint, waitBetween uint64, perNum bool) (*model.AttemptLeaving, *model.AppError)
	// SetAttemptAbandoned(attemptId int64) (*model.AttemptLeaving, *model.AppError)
	SetAttemptAbandonedWithParams(attemptId int64, maxAttempts uint, sleep uint64, vars map[string]string, perNum bool,
		excludeNum, redial bool, desc *string, stickyAgentId *int32) (*model.AttemptLeaving, *model.AppError)

	CancelAttemptAndReleaseAgent(ctx context.Context, attemptID, agendHoldSec int) *model.AppError
	SetAttemptWaitingAgent(attemptId int64, agentHoldSec int) *model.AppError
	SetAttemptMissedAgent(attemptId int64, agentHoldSec int) (*model.MissedAgent, *model.AppError)
	SetAttemptMissed(id int64, agentHoldTime int, maxAttempts uint, waitBetween uint64, perNum bool) (*model.MissedAgent, *model.AppError)
	SetAttemptResult(id int64, result, channelState string, agentHoldTime int, vars map[string]string,
		maxAttempts uint, waitBetween uint64, perNum bool, desc *string, stickyAgentId *int32) (*model.MissedAgent, *model.AppError)
	CallbackReporting(attemptId int64, callback *model.AttemptCallback, maxAttempts uint, waitBetween uint64, byNum bool) (*model.AttemptReportingResult, *model.AppError)

	SaveToHistory() ([]*model.HistoryAttempt, *model.AppError)
	GetTimeouts(nodeId string) ([]*model.AttemptReportingTimeout, *model.AppError)
	SetTimeoutError(id int64) *model.AppError
	RenewalProcessing(domainId, attId int64, renewalSec uint32) (*model.RenewalProcessing, *model.AppError)

	// CHAT TODO
	CreateConversationChannel(parentChannelId, name string, attemptId int64) (string, *model.AppError)

	RefreshQueueStatsLast2H() *model.AppError

	TransferredTo(id, toId int64) *model.AppError
	TransferredFrom(id, toId int64, toAgentId int, toAgentSessId string) *model.AppError
	TransferredIM(fromId, toId int64, fromAgentId, toAgentId int) *model.AppError
	CancelAgentDistribute(agentId int) ([]int64, *model.AppError)
	SetExpired(limit int) ([]*model.ExpiredMember, *model.AppError)

	StoreForm(attemptId int64, form []byte, fields map[string]string) *model.AppError
	StoreFormFields(attemptId int64, fields map[string]string) *model.AppError

	CleanAttempts(nodeId string) *model.AppError
	FlipResource(attemptId int64, skippResources []int) (*model.AttemptFlipResource, *model.AppError)
	FlipCommunication(attemptId int64, tried []int, called bool, maxAttempts uint, perNumbers bool) (*model.AttemptFlipCommunication, *model.AppError)
	SetAttemptNoResources(attemptId int64, sleep uint64) (*model.AttemptLeaving, *model.AppError)

	Intercept(ctx context.Context, domainId, attemptId int64, agentId int32) (int, *model.AppError)
	WaitingList(ctx context.Context) ([]*model.MemberWaitingByUsers, *model.AppError)
	UpdateProcessingFormAtHistory(ctx context.Context, id int64, formFields map[string]string) *model.AppError
}

type AgentStore interface {
	Get(id int) (*model.Agent, *model.AppError)
	GetWithContext(ctx context.Context, id int) (*model.Agent, *model.AppError)
	GetChannelTimeout() ([]*model.ChannelTimeout, *model.AppError)

	SetOnline(agentId int, onDemand bool) (*model.AgentOnlineData, *model.AppError)
	SetOnlineAtomic(ctx context.Context, status *model.AgentOnlineRequest) (*model.SetOnlineAtomicResponse, *model.AppError)
	WaitingChannel(agentId int, channel string) (int64, *model.AppError)

	SetOnBreak(agentId int) *model.AppError

	SetStatus(agentId int, status string, payload, statusComment *string) *model.AppError
	// SetOffline is SetStatus to offline that also returns the unfinished Email attempts of the agent.
	SetOffline(agentId int, payload, statusComment *string) (*model.AgentOfflineResult, *model.AppError)

	CreateMissed(missed *model.MissedAgentAttempt) *model.AppError

	ReservedForAttemptByNode(nodeId string) ([]*model.AgentsForAttempt, *model.AppError)

	MissedAttempt(agentId int, attemptId int64, cause string) *model.AppError
	ConfirmAttempt(agentId int, attemptId int64) ([]string, *model.AppError)

	RefreshAgentPauseCauses() *model.AppError
	RefreshAgentStatistics() *model.AppError

	GetNoAnswerChannels(agentId int, queueTypes []int) ([]*model.CallNoAnswer, *model.AppError)

	OnlineWithOutActive(sec int) ([]model.AgentHashKey, *model.AppError)
	LosePredictAttempt(id int) *model.AppError
	CheckAllowPause(domainId int64, agentId int) (bool, *model.AppError)
	AgentTriggerJob(ctx context.Context, domainId, userId int64, triggerId int32) (*model.AgentTriggerJob, *model.AppError)
}

type TeamStore interface {
	Get(id int) (*model.Team, *model.AppError)
}

type GatewayStore interface {
	Get(id int64) (*model.SipGateway, *model.AppError)
}

type StatisticStore interface {
	RefreshInbound1H() *model.AppError
	LibVersion() (string, *model.AppError)
}

type TriggerStore interface {
	ScheduleNewJobs() *model.AppError
	FetchIdleJobs(node string, limit int) ([]model.TriggerJob, *model.AppError)
	SetError(job *model.TriggerJob, jobErr error) *model.AppError
	SetResult(job *model.TriggerJob) *model.AppError
	CleanActive(nodeId string) *model.AppError
}
