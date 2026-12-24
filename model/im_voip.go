package model

// ImVoipContact is the SIP route of the IM contact resolved by im-account-service (voip.Identity).
type ImVoipContact struct {
	Id        string // SIP user
	Name      string
	Realm     string
	Variables map[string]string
	// HangupCause is set when the call to this contact must not be originated.
	HangupCause string
	// Decline is the reason of the HangupCause (voip.DeclineCode: status message) to log.
	Decline string
}

// Endpoint is the FreeSWITCH dial string of the contact.
func (c *ImVoipContact) Endpoint() string {
	return "sofia/sip/" + c.Id + "@" + c.Realm
}

// SipCodeToHangupCause maps the SIP decline status of the voip contact to the FreeSWITCH hangup cause.
func SipCodeToHangupCause(code int32) string {
	switch code {
	case 404:
		return "UNALLOCATED_NUMBER"
	case 480:
		return "NO_USER_RESPONSE"
	case 486:
		return "USER_BUSY"
	default:
		return "CALL_REJECTED"
	}
}
