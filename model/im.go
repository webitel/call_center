package model

type IMTimeoutReason string

func (r IMTimeoutReason) String() string { return string(r) }

const (
	IMTimeoutReasonNone   IMTimeoutReason = ""
	IMTimeoutReasonClient IMTimeoutReason = "client_timeout"
	IMTimeoutReasonAgent  IMTimeoutReason = "agent_timeout"
	IMTimeoutReasonDialog IMTimeoutReason = "dialog_timeout"
)

type InboundIMQueue struct {
	AttemptId           int64             `json:"attempt_id" db:"attempt_id"`
	QueueId             int               `json:"queue_id" db:"queue_id"`
	QueueUpdatedAt      int64             `json:"queue_updated_at" db:"queue_updated_at"`
	Destination         []byte            `json:"destination" db:"destination"`
	Variables           map[string]string `json:"variables" db:"variables"`
	Name                string            `json:"name" db:"name"`
	TeamUpdatedAt       *int64            `json:"team_updated_at" db:"team_updated_at"`
	ListCommunicationId *int64            `json:"list_communication_id" db:"list_communication_id"`
	AgentUpdatedAt      *int64            `json:"agent_updated_at" db:"agent_updated_at"`

	ThreadId        string `json:"thread_id" db:"thread_id"`
	ThreadCreatedAt int64  `json:"thread_created_at" db:"thread_created_at"`
}

type IMSystemMetadata struct {
	RemovedMemberId            string `json:"removed_member_id" db:"removed_member_id"`
	RemovedMemberContactId     string `json:"removed_member_contact_id" db:"removed_member_contact_id"`
	TransferredMemberId        string `json:"transferred_member_id" db:"transferred_member_id"`
	TransferredMemberContactId string `json:"transferred_member_contact_id" db:"transferred_member_contact_id"`

	// identity_linked: the guest member (source) is handed over to the authenticated contact (target).
	SourceMemberID string `json:"source_member_id" db:"source_member_id"`
	SourceSub      string `json:"source_sub" db:"source_sub"`
	TargetMemberID string `json:"target_member_id" db:"target_member_id"`
	TargetSub      string `json:"target_sub" db:"target_sub"`
	TargetIss      string `json:"target_iss" db:"target_iss"`
	TargetName     string `json:"target_name" db:"target_name"`

	// thread_merged: the thread is absorbed into the survivor and closed.
	AbsorbedThreadID string `json:"absorbed_thread_id" db:"absorbed_thread_id"`
	SurvivorThreadID string `json:"survivor_thread_id" db:"survivor_thread_id"`
}

const (
	IMSystemTypeBotControlGranted  = "bot_control_granted"
	IMSystemTypeBotControlReleased = "bot_control_released"
	// IMSystemTypeIdentityLinked is written to the thread when a guest logs in and the thread
	// is handed over to the authenticated contact. The conversation continues.
	IMSystemTypeIdentityLinked = "identity_linked"
	IMSystemTypeMemberRemoved  = "member_removed"
	// IMSystemTypeThreadMerged is written to a thread absorbed by a contact merge: the
	// thread is closed and the conversation continues in the survivor thread.
	IMSystemTypeThreadMerged = "thread_merged"
	IMSystemTypeTransfer     = "transfer"
)

type IMSystem struct {
	Type     string           `json:"type" db:"type"`
	Metadata IMSystemMetadata `json:"metadata" db:"metadata"`
}

func (s *IMSystem) AffectsMember(memberID string) bool {
	// Порожній memberID (напр. сесія ще не з'бриджена → agentMemberId == "")
	// НЕ має метчити подію з порожнім Removed/Transferred полем: "" == "" давало
	// хибний cancel і абандонило щойно створене плече при трансфері.
	if memberID == "" {
		return false
	}

	m := s.Metadata
	return m.RemovedMemberId == memberID || m.TransferredMemberId == memberID
}

type IMMessageWrapper struct {
	ID       string    `json:"id"`
	Message  IMMessage `json:"payload"`
	UserID   string    `json:"user_id"`
	DomainID int64     `json:"domain_id"`
	System   *IMSystem `json:"system"`
	Echo     bool      `json:"echo"`
}

// Message описує вкладений об'єкт повідомлення
type IMMessage struct {
	ID        string     `json:"id"`
	ThreadID  string     `json:"thread_id"`
	DomainID  int        `json:"domain_id"`
	From      IMEndpoint `json:"from"`
	To        IMEndpoint `json:"to"`
	Text      string     `json:"text"`
	CreatedAt int64      `json:"created_at"` // Unix timestamp у мілісекундах
	System    *IMSystem  `json:"system"`
}

type IMEndpoint struct {
	ID     string `json:"id"`
	Type   int    `json:"type"`
	Sub    string `json:"sub"`
	Issuer string `json:"issuer"`
	Name   string `json:"name"`
}
