package model

import (
	"net/http"
	"testing"
)

func TestEmailJoinIsValid(t *testing.T) {
	const eventId = "00000000-0000-4000-8000-000000000001"

	tests := []struct {
		name string
		edit func(*EmailJoin)
		id   string // empty for a valid request
	}{
		{"valid", func(*EmailJoin) {}, ""},
		{"domain_id", func(j *EmailJoin) { j.DomainId = 0 }, "model.email_join.is_valid.domain_id.app_error"},
		{"thread_id", func(j *EmailJoin) { j.ThreadId = -1 }, "model.email_join.is_valid.thread_id.app_error"},
		{"queue_id", func(j *EmailJoin) { j.QueueId = 0 }, "model.email_join.is_valid.queue_id.app_error"},
		{"empty email_event_id", func(j *EmailJoin) { j.EventId = "" }, "model.email_join.is_valid.email_event_id.app_error"},
		{"urn email_event_id", func(j *EmailJoin) { j.EventId = "urn:uuid:" + eventId }, "model.email_join.is_valid.email_event_id.app_error"},
		{"short email_event_id", func(j *EmailJoin) { j.EventId = eventId[:35] }, "model.email_join.is_valid.email_event_id.app_error"},
		{"priority", func(j *EmailJoin) { j.Priority = -1 }, "model.email_join.is_valid.priority.app_error"},
		{"sticky_agent_id", func(j *EmailJoin) { j.StickyAgentId = -1 }, "model.email_join.is_valid.sticky_agent_id.app_error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			j := EmailJoin{EventId: eventId, DomainId: 1, ThreadId: 2, QueueId: 3}
			tt.edit(&j)

			err := j.IsValid()
			switch {
			case tt.id == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tt.id != "" && (err == nil || err.Id != tt.id || err.StatusCode != http.StatusBadRequest):
				t.Fatalf("got %v, want %s %d", err, tt.id, http.StatusBadRequest)
			}
		})
	}
}
