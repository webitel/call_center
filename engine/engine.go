package engine

import (
	"sync"
	"time"

	"github.com/webitel/call_center/store"
	"github.com/webitel/call_center/utils"
	"github.com/webitel/wlog"
)

type App interface {
	IsReady() bool
}

type EngineImp struct {
	app               App
	nodeId            string
	store             store.Store
	startOnce         sync.Once
	pollingInterval   time.Duration
	watcher           *utils.Watcher
	enableOmnichannel bool
	emailQueueBatch   int
	log               *wlog.Logger
}

// NewEngine distributes Email queues in the same cycle when emailQueueBatch > 0.
func NewEngine(app App, id string, s store.Store, enableOmnichannel bool, emailQueueBatch int, pollingInterval time.Duration, log *wlog.Logger) Engine {
	return &EngineImp{
		app:               app,
		nodeId:            id,
		store:             s,
		pollingInterval:   pollingInterval,
		enableOmnichannel: enableOmnichannel,
		emailQueueBatch:   emailQueueBatch,
		log: log.With(
			wlog.Namespace("context"),
			wlog.String("name", "engine"),
		),
	}
}

func (e *EngineImp) Start() {
	e.log.Info("starting engine service")
	e.UnReserveMembers()
	//e.CleanAllAttempts()
	e.startOnce.Do(func() {
		e.watcher = utils.MakeWatcher("Engine", int(e.pollingInterval.Milliseconds()), e.ReserveMembers)
		go e.watcher.Start()
	})
}

func (e *EngineImp) Stop() {
	if e.watcher != nil {
		e.watcher.Stop()
	}
	e.UnReserveMembers()
}
