package grpc_api

import (
	"context"
	"net/http"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/webitel/call_center/model"
)

func TestEmailJoinStatus(t *testing.T) {
	appErr := model.NewAppError("t", "t.id", nil, "", http.StatusPreconditionFailed)
	if err := emailJoinError(context.Background(), appErr); err != appErr {
		t.Errorf("got %v, want the AppError for the interceptor", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := status.Code(emailJoinError(ctx, appErr)); got != codes.Canceled {
		t.Errorf("canceled context: got %s", got)
	}
}
