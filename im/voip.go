package im

import (
	"context"
	"fmt"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/webitel/engine/pkg/wbt"
	"github.com/webitel/wlog"

	v "github.com/webitel/call_center/gen/im/service/voip/v1"
	"github.com/webitel/call_center/model"
)

const ServiceNameAccount = "im-account-service"

// startVoip connects to the im-account-service: its server certificate is issued for its own name,
// so the TLS config of the im-gateway-service is cloned with that ServerName.
func (cm *Client) startVoip() {
	var opts []wbt.Option
	if cm.tls != nil {
		t := cm.tls.Clone()
		t.ServerName = ServiceNameAccount
		opts = append(opts, wbt.WithGrpcOptions(
			grpc.WithTransportCredentials(credentials.NewTLS(t)),
		))
	}

	var err error
	if cm.voip, err = wbt.NewClient(cm.consulAddr, ServiceNameAccount, v.NewIdentityClient, opts...); err != nil {
		cm.log.Error("creating im voip service connection", wlog.Err(err))
	}
}

// GetVoipContact resolves the IM contact (id) to call over SIP ; nil - not found.
// app is the Mobile Voice SDK application (client_id) the caller [from] calls VIA ; empty - not set.
// from is the IM contact id of the caller ([bot] or [webitel] user), e.g. the display number of the resource ;
// empty - the call center itself is the caller.
func (cm *Client) GetVoipContact(ctx context.Context, domainId int64, id, from, app string) (*model.ImVoipContact, error) {
	if cm.voip == nil {
		return nil, fmt.Errorf("im voip service is not started")
	}

	res, err := cm.voip.Api.GetContact(ctx, &v.ContactRequest{
		Size: 1,
		Dc:   domainId,
		Id:   []string{id},
		From: voipCaller(from, app),
	})
	if err != nil {
		return nil, err
	}

	if len(res.GetData()) == 0 {
		return nil, nil
	}

	c := res.GetData()[0]
	contact := &model.ImVoipContact{
		Id:        c.GetId(),
		Name:      c.GetName(),
		Realm:     c.GetRealm(),
		Variables: c.GetVar(),
	}

	// TODO: temporary - without the caller [from] its policy is not enforced until the call center gets its trusted caller ;
	// the [to] declines are still applied.
	if d := c.GetDecline(); from == "" && (d == v.DeclineCode_DECLINE_FROM_UNAUTHENTICATED || d == v.DeclineCode_DECLINE_FROM_NOT_PERMITTED) {
		cm.log.Warn("im voip contact " + id + ": ignored caller decline " + d.String() + ": " + c.GetStatus().GetMessage())
	} else if st := c.GetStatus(); st != nil && st.GetCode() != 0 {
		contact.HangupCause = model.SipCodeToHangupCause(st.GetCode())
		contact.Decline = d.String() + ": " + st.GetMessage()
	} else if c.GetUser().GetDoNotCall() || c.GetWebitel().GetDoNotCall() || c.GetBot().GetDoNotCall() {
		contact.HangupCause = model.SipCodeToHangupCause(603)
		contact.Decline = "do not call"
	}

	return contact, nil
}

// voipCaller is the caller of the contact: with the app - the IM end-User VIA that App,
// otherwise the IM contact ([bot] or [webitel] user).
func voipCaller(from, app string) *v.InputPeer {
	if from == "" {
		return nil
	}

	if app != "" {
		return &v.InputPeer{Kind: &v.InputPeer_User{User: &v.InputUser{Id: from, App: app}}}
	}

	return &v.InputPeer{Kind: &v.InputPeer_Id{Id: from}}
}
