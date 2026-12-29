package app

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"
	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"

	"github.com/webitel/engine/pkg/wbt/flow"
	"github.com/webitel/storage/pkg/sysurl"
	"github.com/webitel/webitel-go-kit/infra/health"
	healthhttp "github.com/webitel/webitel-go-kit/infra/health/http"
	"github.com/webitel/webitel-go-kit/infra/health/sdnotify"
	otelhealth "github.com/webitel/webitel-go-kit/infra/otel/instrumentation/health"
	otelsdk "github.com/webitel/webitel-go-kit/infra/otel/sdk"
	"github.com/webitel/webitel-go-kit/pkg/presign"
	"github.com/webitel/wlog"

	"github.com/webitel/call_center/agent_manager"
	"github.com/webitel/call_center/call_manager"
	"github.com/webitel/call_center/chat"
	"github.com/webitel/call_center/cluster"
	"github.com/webitel/call_center/engine"
	"github.com/webitel/call_center/im"
	"github.com/webitel/call_center/model"
	"github.com/webitel/call_center/mq"
	"github.com/webitel/call_center/mq/rabbit"
	"github.com/webitel/call_center/queue"
	"github.com/webitel/call_center/store"
	"github.com/webitel/call_center/store/sqlstore"
	"github.com/webitel/call_center/trigger"
	// -------------------- plugin(s) -------------------- //
	_ "github.com/webitel/webitel-go-kit/infra/otel/sdk/log/otlp"
	_ "github.com/webitel/webitel-go-kit/infra/otel/sdk/log/stdout"
	_ "github.com/webitel/webitel-go-kit/infra/otel/sdk/metric/otlp"
	_ "github.com/webitel/webitel-go-kit/infra/otel/sdk/metric/prometheus"
	_ "github.com/webitel/webitel-go-kit/infra/otel/sdk/metric/stdout"
	_ "github.com/webitel/webitel-go-kit/infra/otel/sdk/trace/otlp"
	_ "github.com/webitel/webitel-go-kit/infra/otel/sdk/trace/stdout"
)

type App struct {
	id             *string
	publicId       string
	Store          store.Store
	MQ             mq.MQ
	Log            *wlog.Logger
	configFile     string
	config         atomic.Value
	cluster        cluster.Cluster
	engine         engine.Engine
	emailLifecycle *engine.EmailLifecycleWatcher
	emailPublisher *engine.EmailPublisher
	dialing        queue.Dialing
	GrpcServer     *GrpcServer
	agentManager   agent_manager.AgentManager
	callManager    call_manager.CallManager
	flowManager    flow.FlowManager
	chatManager    *chat.ChatManager
	triggerManager *trigger.Manager
	health         *health.Registry

	ctx              context.Context
	otelShutdownFunc otelsdk.ShutdownFunc
	IM               *im.Client
}

func New(options ...string) (outApp *App, outErr error) {
	app := &App{
		ctx: context.Background(),
	}

	defer func() {
		if outErr != nil {
			app.Shutdown()
		}
	}()

	if err := app.LoadConfig(app.configFile); err != nil {
		return nil, err
	}
	config := app.Config()
	// TODO
	app.setServiceId(app.Config().ServiceSettings.NodeId)

	logConfig := &wlog.LoggerConfiguration{
		EnableConsole: config.Log.Console,
		ConsoleJson:   false,
		ConsoleLevel:  config.Log.Lvl,
	}

	if config.Log.File != "" {
		logConfig.FileLocation = config.Log.File
		logConfig.EnableFile = true
		logConfig.FileJson = true
		logConfig.FileLevel = config.Log.Lvl
	}

	if config.Log.Otel {
		// TODO
		var err error
		logConfig.EnableExport = true
		app.otelShutdownFunc, err = otelsdk.Configure(
			app.ctx,
			otelsdk.WithResource(resource.NewSchemaless(
				semconv.ServiceName(model.ServiceName),
				semconv.ServiceVersion(model.CurrentVersion),
				semconv.ServiceInstanceID(*app.id),
				semconv.ServiceNamespace("webitel"),
			)),
		)
		if err != nil {
			return nil, err
		}
	}
	app.Log = wlog.NewLogger(logConfig)

	wlog.RedirectStdLog(app.Log)
	wlog.InitGlobalLogger(app.Log)

	app.Log.Info("server is initializing...")

	healthLog := slog.New(wlog.NewSlogHandler(app.Log))

	var healthMetrics *otelhealth.Transport
	if config.Log.Otel {
		healthMetrics = otelhealth.NewTransport()
	}

	// nil when NOTIFY_SOCKET is unset or HEALTH_ADDRESS is empty; WithTransport skips nil.
	app.health = health.New(health.DefaultConfig(), healthLog,
		health.WithTransport(sdnotify.New(
			sdnotify.WithLogger(healthLog),
			sdnotify.WithStartTimeout(time.Duration(config.Health.StartTimeout)*time.Second),
		)),
		health.WithTransport(healthhttp.NewServer(config.Health.Address, healthhttp.WithLogger(healthLog))),
		health.WithTransport(healthMetrics),
	)
	if err := app.health.Start(app.ctx); err != nil {
		return nil, fmt.Errorf("unable to start health registry: %w", err)
	}

	sqlSupplier := sqlstore.NewSqlSupplier(app.Config().SqlSettings)

	app.Store = store.NewLayeredStore(sqlSupplier)
	app.MQ = mq.NewMQ(rabbit.NewRabbitMQ(app.Config().MessageQueueSettings, app.GetInstanceId(), app.Log))
	go app.listenSystemSettingEvents(app.MQ.ConsumeSystemSettingEvent())

	if cl, err := cluster.NewCluster(*app.id, app.Config().DiscoverySettings.Url, app.Store.Cluster(), app.health.ReadyFunc(), app.Log); err != nil {
		return nil, err
	} else {
		app.cluster = cl
	}

	t, err := LoadTlsCreds(config.Tls)
	if err != nil {
		return nil, err
	}
	app.IM = im.NewClient(config.DiscoverySettings.Url, app.MQ.ConsumeIMEvent(), app.Log, t)
	app.IM.Start()

	if app.GrpcServer, err = NewGrpcServer(app.Config().ServerSettings, app.Log); err != nil {
		return nil, errors.Wrapf(err, "unable to initialize grpc server")
	}

	if err := app.cluster.Setup(); err != nil {
		return nil, errors.Wrapf(err, "unable to initialize cluster")
	}

	advertise, err := app.GrpcServer.AdvertiseAddr()
	if err != nil {
		return nil, errors.Wrapf(err, "resolve grpc advertise address; set GRPC_ADDR to a specific IP")
	}

	if err := app.cluster.Start(advertise.Addr().String(), int(advertise.Port())); err != nil {
		return nil, err
	}

	mac, err := presign.NewMAC()
	if err != nil {
		return nil, errors.Wrap(err, "sys url signer")
	}
	sysURL, err := sysurl.NewBuilder(mac)
	if err != nil {
		return nil, err
	}

	app.callManager = call_manager.NewCallManager(app.GetInstanceId(), app.Cluster().ServiceDiscovery(), app.MQ, sysURL, app.Log)
	app.callManager.Start()

	emailQueueBatch := 0
	if qs := app.Config().EmailSettings; qs.EmailDistribution {
		if qs.EmailDistributionQueueBatch <= 0 {
			return nil, errors.New("email distribution: queue batch must be positive")
		}
		emailQueueBatch = qs.EmailDistributionQueueBatch
	}
	app.engine = engine.NewEngine(app, *app.id, app.Store, app.Config().QueueSettings.EnableOmnichannel,
		emailQueueBatch, app.Config().QueueSettings.PollingInterval, app.Log)
	app.engine.Start()

	// Releases offers and applies deadlines; off until Workspace can see the transitions.
	if qs := app.Config().EmailSettings; qs.EmailLifecycle {
		settings := engine.EmailLifecycleSettings{
			Interval:         qs.EmailLifecycleInterval,
			Batch:            qs.EmailLifecycleBatch,
			LockTimeout:      qs.EmailLifecycleLockTimeout,
			StatementTimeout: qs.EmailLifecycleStatementTimeout,
		}
		if err := settings.Validate(); err != nil {
			return nil, err
		}
		app.emailLifecycle = engine.NewEmailLifecycleWatcher(app.Store.Member(), settings, app.Log)
		app.emailLifecycle.Start()
	}
	// Sends Email attempt snapshots to email-service; off until its consumer queue exists.
	if qs := app.Config().EmailSettings; qs.EmailAttemptPublisher {
		settings := engine.EmailPublisherSettings{
			Interval:         qs.EmailAttemptPublisherInterval,
			Batch:            qs.EmailAttemptPublisherBatch,
			Lease:            qs.EmailAttemptPublisherLease,
			ConfirmTimeout:   qs.EmailAttemptPublisherConfirmTimeout,
			Retention:        qs.EmailAttemptOutboxRetention,
			CommandRetention: qs.EmailAttemptOutboxCommandRetention,
		}
		if err := settings.Validate(); err != nil {
			return nil, err
		}
		app.emailPublisher = engine.NewEmailPublisher(app.Store.Member(),
			rabbit.NewEmailSnapshotPublisher(app.Config().MessageQueueSettings.Url, settings.ConfirmTimeout), settings, app.GetInstanceId(), app.Log)
		app.emailPublisher.Start()
	}

	app.agentManager = agent_manager.NewAgentManager(app.GetInstanceId(), app.Store, app.MQ, app.Log)
	app.agentManager.SetHookAutoOfflineAgent(app.hookAutoOfflineAgent)
	app.agentManager.Start()

	app.flowManager = flow.NewFlowManager(app.Config().DiscoverySettings.Url)
	if err := app.flowManager.Start(); err != nil {
		return nil, err
	}

	app.chatManager = chat.NewChatManager(app.Config().DiscoverySettings.Url, app.MQ, app.Log)
	if err := app.chatManager.Start(); err != nil {
		return nil, err
	}

	app.dialing = queue.NewDialing(app, app.MQ, app.callManager, app.agentManager, app.Store, app.Config().QueueSettings.BridgeSleep)
	app.dialing.Start()

	app.triggerManager = trigger.NewManager(*app.id, app.Store, app.flowManager, app.Log)
	if err := app.triggerManager.Start(); err != nil {
		return nil, err
	}

	// Critical is node-local only: a shared one drops the whole fleet at once.
	app.health.Critical(health.SystemGRPC, health.ListenerCheck(app.GrpcServer.Listener()))
	app.health.Informational("freeswitch", app.callManager.Ready)
	app.health.Informational(health.SystemPostgreSQL, sqlSupplier.Ping)
	app.health.Informational(health.SystemRabbitMQ, app.MQ.Ping)

	return app, outErr
}

func (app *App) Context() context.Context { return app.ctx }

func (app *App) IsReady() bool {
	// TODO check connect to db, rabbit, grpc
	return app.callManager.CountConnection() > 0
}

func (app *App) FlowManager() flow.FlowManager {
	return app.flowManager
}

func (app *App) Queue() queue.Dialing {
	return app.dialing
}

func (app *App) Master() bool {
	return app.cluster.Master()
}

func (app *App) QueueSettings() model.QueueSettings {
	return app.Config().QueueSettings
}

func (app *App) EmailSettings() model.EmailSettings {
	return app.Config().EmailSettings
}

func (app *App) Shutdown() {
	app.Log.Info("stopping Server...")

	if app.health != nil {
		ctx, cancel := context.WithTimeout(context.Background(),
			time.Duration(app.Config().Health.StopTimeout)*time.Second)

		if err := app.health.Shutdown(ctx); err != nil {
			app.Log.Error(fmt.Sprintf("health shutdown: %s", err.Error()), wlog.Err(err))
		}

		cancel()
	}

	if app.cluster != nil {
		app.cluster.Stop()
	}

	if app.emailLifecycle != nil {
		app.emailLifecycle.Stop()
	}
	if app.emailPublisher != nil {
		app.emailPublisher.Stop()
	}

	if app.engine != nil {
		app.engine.Stop()
	}

	if app.dialing != nil {
		app.dialing.Stop()
	}

	if app.agentManager != nil {
		app.agentManager.Stop()
	}

	if app.callManager != nil {
		app.callManager.Stop()
	}

	if app.flowManager != nil {
		app.flowManager.Stop()
	}

	if app.chatManager != nil {
		app.chatManager.Stop()
	}

	if app.triggerManager != nil {
		app.triggerManager.Stop()
	}

	if app.MQ != nil {
		app.MQ.Close()
	}

	if app.IM != nil {
		app.IM.Close()
	}

	if app.otelShutdownFunc != nil {
		app.otelShutdownFunc(app.ctx)
	}
}

func (a *App) setServiceId(id *string) {
	a.id = id
	a.publicId = fmt.Sprintf("%s-%s", model.ServiceName, *a.id)
}

func (a *App) GetInstanceId() string {
	return a.publicId
}

func (a *App) IMClient() *im.Client {
	return a.IM
}
