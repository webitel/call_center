package grpc_api

import (
	"context"

	"google.golang.org/grpc/status"

	"github.com/webitel/call_center/gen/cc"
	"github.com/webitel/call_center/model"
)

// EmailJoinToQueue maps the request to model.EmailJoin, which validates itself in the Manager.
func (api *member) EmailJoinToQueue(ctx context.Context, in *cc.EmailJoinToQueueRequest) (*cc.EmailJoinToQueueResponse, error) {
	join := model.EmailJoin{
		EventId:         in.GetEmailEventId(),
		DomainId:        in.GetDomainId(),
		ThreadId:        in.GetThreadId(),
		QueueId:         in.GetQueueId(),
		Priority:        in.GetPriority(),
		StickyAgentId:   in.GetStickyAgentId(),
		ExtraEmailCount: in.GetExtraEmailCount(),
		FromAddress:     in.GetFromAddress(),
	}

	res, err := api.app.Queue().Manager().DistributeEmailToQueue(ctx, join)
	if err != nil {
		return nil, emailJoinError(ctx, err)
	}

	return &cc.EmailJoinToQueueResponse{
		AttemptId: res.AttemptId,
		QueueId:   res.QueueId,
	}, nil
}

// emailJoinError leaves the AppError to the interceptor, which sends it as JSON;
// a call cancelled by the client keeps its own gRPC code.
func emailJoinError(ctx context.Context, err *model.AppError) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return status.FromContextError(ctxErr).Err()
	}

	return err
}
