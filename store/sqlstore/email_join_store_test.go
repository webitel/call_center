package sqlstore

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/lib/pq"

	"github.com/webitel/call_center/model"
)

// 503 is the status flow_manager retries.
func TestEmailJoinError(t *testing.T) {
	const prefix = "store.sql_member.email_join."

	tests := []struct {
		name string
		err  error
		id   string
		code int
	}{
		{"queue not found", &pq.Error{Code: emailJoinQueueNotFound}, prefix + "queue_not_found", http.StatusNotFound},
		{"queue type", &pq.Error{Code: emailJoinQueueType}, prefix + "queue_type", http.StatusPreconditionFailed},
		{"queue disabled", &pq.Error{Code: emailJoinQueueDisabled}, prefix + "queue_disabled", http.StatusPreconditionFailed},
		{"queue precondition", &pq.Error{Code: emailJoinQueuePrecondition}, prefix + "queue_precondition", http.StatusPreconditionFailed},
		{"invalid priority", &pq.Error{Code: emailJoinPriorityInvalid}, model.EmailJoinInvalidPriority, http.StatusBadRequest},
		{"wrapped invalid priority", fmt.Errorf("join: %w", &pq.Error{Code: emailJoinPriorityInvalid}), model.EmailJoinInvalidPriority, http.StatusBadRequest},
		{"invalid argument", &pq.Error{Code: "22P02"}, model.EmailJoinInvalidArguments, http.StatusBadRequest},
		{"serialization failure", &pq.Error{Code: "40001"}, prefix + "unavailable", http.StatusServiceUnavailable},
		{"lock timeout", &pq.Error{Code: "55P03"}, prefix + "unavailable", http.StatusServiceUnavailable},
		{"statement timeout", &pq.Error{Code: "57014"}, prefix + "unavailable", http.StatusServiceUnavailable},
		{"connection failure", &pq.Error{Code: "08006"}, prefix + "unavailable", http.StatusServiceUnavailable},
		{"wrapped", fmt.Errorf("join: %w", &pq.Error{Code: "55P03"}), prefix + "unavailable", http.StatusServiceUnavailable},
		{"canceled", context.Canceled, prefix + "unavailable", http.StatusServiceUnavailable},
		{"unique violation", &pq.Error{Code: "23505"}, prefix + "app_error", http.StatusInternalServerError},
		{"unknown", errors.New("boom"), prefix + "app_error", http.StatusInternalServerError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, code := emailJoinError(tt.err)
			if id != tt.id || code != tt.code {
				t.Fatalf("got %s %d, want %s %d", id, code, tt.id, tt.code)
			}
		})
	}
}
