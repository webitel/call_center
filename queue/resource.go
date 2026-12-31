package queue

import (
	"context"
	"math/rand"
	"net/http"
	"sync"

	"github.com/webitel/wlog"

	"github.com/webitel/call_center/model"
	"github.com/webitel/call_center/utils"
)

const (
	MASK_CHAR_UPPER = 'X'
	MASK_CHAR_LOWER = 'x'
)

type ResourceObject interface {
	Name() string
	IsExpire(updatedAt int64) bool
	CheckCodeError(errorId string) bool
	GetDisplay() string
	Id() int
	SuccessivelyErrors() uint16
	Variables() map[string]string
	Take(cancel <-chan struct{}) *model.AppError
	Gateway() *model.SipGateway
	// IsApp: the resource calls the Mobile Voice SDK application (IM contact), Gateway() is empty.
	IsApp() bool
	// AppId is the Mobile Voice SDK application (client_id) of the [app] resource ; empty - not set.
	AppId() string
	Log() *wlog.Logger
	SetSuccessivelyErrors(se uint16)
}

//type Gateway interface {
//	GetId() int64
//	Name() string
//	Variables() map[string]string
//	Endpoint(destination string) string
//}

type Resource struct {
	id                    int
	updatedAt             int64
	name                  string
	rps                   uint16
	rateLimiter           *utils.RateLimiter
	variables             map[string]string
	displayNumbers        []string
	errorIds              model.StringArray
	successivelyErrors    uint16
	maxSuccessivelyErrors uint16
	gatewayId             *int64
	emailProfileId        *int
	gateway               model.SipGateway
	app                   bool
	appId                 string
	log                   *wlog.Logger
	sync.RWMutex
}

func NewResource(config *model.OutboundResource, gw model.SipGateway, log *wlog.Logger) (ResourceObject, *model.AppError) {
	r := &Resource{
		id:                    config.Id,
		updatedAt:             config.UpdatedAt,
		name:                  config.Name,
		rps:                   config.Rps,
		errorIds:              nil,
		successivelyErrors:    config.SuccessivelyErrors,
		maxSuccessivelyErrors: config.MaxSuccessivelyErrors,
		variables:             model.MapStringInterfaceToString(config.Variables),
		displayNumbers:        config.DisplayNumbers,
		gateway:               gw,
		app:                   config.IsApp(),
		appId:                 config.Parameters.App,
		log: log.With(
			wlog.String("scope", "resource"),
			wlog.Int("resource_id", config.Id),
			wlog.Int64("gateway_id", gw.Id),
		),
	}

	if config.ErrorIds != nil {
		r.errorIds = config.ErrorIds
	}

	r.gateway.IgnoreEarlyMedia = config.Parameters.IgnoreEarlyMedia
	r.gateway.SipCidType = config.Parameters.SipCidType

	if r.rps > 0 {
		r.rateLimiter = utils.NewRateLimiter(config.Rps)
	}

	return r, nil
}

func (r *Resource) Name() string {
	return r.name
}

func (r *Resource) Log() *wlog.Logger {
	return r.log
}

func (r *Resource) GetDisplay() string {
	l := len(r.displayNumbers)
	if l == 0 {
		return ""
	} else {
		return r.displayNumbers[rand.Intn(l)]
	}
}

func (r *Resource) IsExpire(updatedAt int64) bool {
	return r.updatedAt != updatedAt
}

func (r *Resource) Id() int {
	return r.id
}

func (r *Resource) SuccessivelyErrors() uint16 {
	r.RLock()
	se := r.successivelyErrors
	r.RUnlock()
	return se
}

func (r *Resource) SetSuccessivelyErrors(se uint16) {
	r.Lock()
	r.successivelyErrors = se
	r.Unlock()
}

func (r *Resource) IsApp() bool {
	return r.app
}

func (r *Resource) AppId() string {
	return r.appId
}

func (r *Resource) Variables() map[string]string {
	if r.app {
		return r.variables
	}

	return model.UnionStringMaps(
		r.variables,
		r.gateway.Variables(),
	)
}

func (r *Resource) Gateway() *model.SipGateway {
	return &r.gateway
}

func (r *Resource) Take(cancel <-chan struct{}) *model.AppError {
	if r.rateLimiter == nil {
		return nil
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()

	go func() {
		select {
		case <-cancel:
			stop()
		case <-ctx.Done():
		}
	}()

	if err := r.rateLimiter.Wait(ctx); err != nil {
		return model.NewAppError("queue", "queue.take.cancelled", nil, err.Error(), http.StatusServiceUnavailable)
	}

	return nil
}

func (r *Resource) CheckCodeError(errorCode string) bool {
	if r.maxSuccessivelyErrors < 1 || r.errorIds == nil {
		return false
	}

	e := []rune(errorCode)
	for _, v := range r.errorIds {
		if !checkCodeMask(v, e) {
			return true
		}
	}
	return false
}

func checkCodeMask(maskCode string, code []rune) bool {
	if len(maskCode) != len(code) {
		return false
	}

	for i, v := range maskCode {
		if v == MASK_CHAR_UPPER || v == MASK_CHAR_LOWER {
			continue
		}
		if v != code[i] {
			return true
		}
	}
	return false
}
