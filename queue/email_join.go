package queue

import (
	"context"

	"github.com/webitel/wlog"

	"github.com/webitel/call_center/model"
)

// DistributeEmailToQueue puts an email-service Thread into an Inbound Email Queue. The
// store validates the queue in its transaction, so the queue cache is not used.
func (qm *Manager) DistributeEmailToQueue(ctx context.Context, in model.EmailJoin) (*model.EmailJoinAttempt, *model.AppError) {
	log := qm.log.With(
		wlog.String("email_event_id", in.EventId),
		wlog.Int64("domain_id", in.DomainId),
		wlog.Int64("email_thread_id", in.ThreadId),
		wlog.Int("requested_queue_id", int(in.QueueId)),
	)

	if err := in.IsValid(); err != nil {
		return nil, err
	}

	res, err := qm.store.Member().DistributeEmailToQueue(ctx, in, qm.app.EmailSettings().EmailCommandLockTimeout)
	if err != nil {
		return nil, err
	}

	log = log.With(
		wlog.Int("queue_id", int(res.QueueId)),
		wlog.Int64("attempt_id", res.AttemptId),
		wlog.String("result", res.Result),
	)
	if res.ReplayedWithAnotherQueue(in.QueueId) {
		log.Warn("email join replayed with another queue; the result of the first call is returned",
			wlog.Int("first_requested_queue_id", int(res.RequestedQueueId)))
	} else {
		log.Info("email joined to queue")
	}

	return res, nil
}
