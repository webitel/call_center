package im

import (
	"context"

	"google.golang.org/grpc/metadata"

	thread "github.com/webitel/call_center/gen/im/api/gateway/v1"
)

// ClientMemberID returns the thread member id of the client (customer) side of the session.
func (s *Session) ClientMemberID() string {
	s.RLock()
	defer s.RUnlock()

	return s.clientMemberId
}

// ClientSub returns the sub of the client (customer) side of the session.
func (s *Session) ClientSub() string {
	s.RLock()
	defer s.RUnlock()

	return s.subMember
}

// setClient re-points the client side of the session to another thread member.
func (s *Session) setClient(memberID, sub string) {
	s.Lock()
	s.clientMemberId = memberID
	s.subMember = sub
	s.Unlock()
}

// relinkClient hands the client side over from the guest (source) to the authenticated
// contact (target) after an identity_linked system message. It reports whether the session
// was changed. The source is matched by member id; when the session has no member id
// (legacy destination without one) it falls back to the client sub.
func (s *Session) relinkClient(sourceMemberID, sourceSub, targetMemberID, targetSub string) bool {
	if targetMemberID == "" || targetSub == "" {
		return false
	}

	s.Lock()
	defer s.Unlock()

	matched := (s.clientMemberId != "" && s.clientMemberId == sourceMemberID) ||
		(s.clientMemberId == "" && sourceSub != "" && s.subMember == sourceSub)
	if !matched {
		return false
	}

	s.clientMemberId = targetMemberID
	s.subMember = targetSub

	return true
}

// ReconcileClient compares the client stored in the member destination with the current
// thread participants. When the guest has already been replaced by the authenticated contact
// (identity_linked happened before this session was created), the session is re-pointed to
// the current Owner client. cc_member.destination is intentionally left untouched.
// It returns true when the session client was changed.
func (s *Session) ReconcileClient(ctx context.Context) (bool, error) {
	thr, err := s.cli.Api.Get(
		metadata.NewOutgoingContext(ctx, s.hdrs),
		&thread.GetThreadRequest{Id: s.threadId},
	)
	if err != nil {
		return false, err
	}

	s.RLock()
	curMemberID, curSub := s.clientMemberId, s.subMember
	s.RUnlock()

	memberID, sub, ok := currentClient(thr.GetMembers(), curMemberID, curSub)
	if !ok || (memberID == curMemberID && sub == curSub) {
		return false, nil
	}

	s.setClient(memberID, sub)

	return true, nil
}

// currentClient picks the active client (Owner, not a bot, not an internal webitel user)
// among the thread members. The stored client wins while it is still a member.
func currentClient(members []*thread.ThreadMember, memberID, sub string) (string, string, bool) {
	var found *thread.ThreadMember

	for _, m := range members {
		c := m.GetContact()
		if m.GetRole() != thread.ThreadRole_ROLE_OWNER || c == nil || c.GetIsBot() ||
			c.GetIss() == "webitel" || c.GetIss() == "bot" || c.GetType() == "bot" {
			continue
		}

		if (memberID != "" && m.GetId() == memberID) || (memberID == "" && sub != "" && c.GetSub() == sub) {
			return m.GetId(), c.GetSub(), true
		}

		if found == nil {
			found = m
		}
	}

	if found == nil || found.GetId() == "" || found.GetContact().GetSub() == "" {
		return "", "", false
	}

	return found.GetId(), found.GetContact().GetSub(), true
}
