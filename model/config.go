package model

import "time"

const (
	DATABASE_DRIVER_POSTGRES = "postgres"
)

type ServiceSettings struct {
	NodeId *string `flag:"id|1|Service id" json:"id" env:"ID"`
	// ListenAddress         *string
	// ListenInternalAddress *string
}

type LogSettings struct {
	Lvl     string `json:"lvl" flag:"log_lvl|debug|Log level" env:"LOG_LVL"`
	Json    bool   `json:"json" flag:"log_json|false|Log format JSON" env:"LOG_JSON"`
	Otel    bool   `json:"otel" flag:"log_otel|false|Log OTEL" env:"LOG_OTEL"`
	File    string `json:"file" flag:"log_file||Log file directory" env:"LOG_FILE"`
	Console bool   `json:"console" flag:"log_console|false|Log console" env:"LOG_CONSOLE"`
}

type CallSettings struct {
	UseBridgeAnswerTimeout   bool   `json:"use_bridge_answer_timeout" flag:"use_bridge_answer_timeout|0|Bridge answer timeout" env:"USE_BRIDGE_ANSWER_TIMEOUT"`
	ResourceSipCidType       string `json:"resource_cid_type" flag:"resource_cid_type||CID Type: none / Remote-Party-ID / P-Asserted-Identity" env:"RESOURCE_CID_TYPE"`
	ResourceIgnoreEarlyMedia string `json:"resource_ignore_early_media" flag:"resource_ignore_early_media||Ignore Early Media: True / False / Consume / Ring Ready" env:"RESOURCE_IGNORE_EARLY_MEDIA"`
}

type SqlSettings struct {
	DriverName                  *string       `json:"driver_name" flag:"sql_driver_name|postgres|" env:"SQL_DRIVER_NAME"`
	DataSource                  *string       `json:"data_source" flag:"data_source|postgres://postgres:postgres@postgres:5432/webitel?fallback_application_name=engine&sslmode=disable&connect_timeout=10&search_path=call_center|Data source" env:"DATA_SOURCE"`
	DataSourceReplicas          []string      `json:"data_source_replicas" flag:"sql_data_source_replicas" default:"" env:"SQL_DATA_SOURCE_REPLICAS"`
	MaxIdleConns                *int          `json:"max_idle_conns" flag:"sql_max_idle_conns|5|Maximum idle connections" env:"SQL_MAX_IDLE_CONNS"`
	MaxOpenConns                *int          `json:"max_open_conns" flag:"sql_max_open_conns|5|Maximum open connections" env:"SQL_MAX_OPEN_CONNS"`
	ConnMaxLifetimeMilliseconds *int          `json:"conn_max_lifetime_milliseconds" flag:"sql_conn_max_lifetime_milliseconds|300000|Connection maximum lifetime milliseconds" env:"SQL_LIFETIME_MILLISECONDS"`
	Log                         bool          `json:"log" flag:"sql_log|false|Log SQL" env:"SQL_LOG"`
	LogMinDuration              time.Duration `json:"sql_log_min_duration" flag:"sql_log_min_duration|500ms|Log SQL" env:"SQL_LOG_MIN_DURATION"`
	QueryTimeout                *int          `json:"query_timeout" flag:"sql_query_timeout|10|Sql query timeout seconds" env:"QUERY_TIMEOUT"`
}

type MessageQueueSettings struct {
	Url   string `flag:"amqp|amqp://admin:admin@rabbit:5672?heartbeat=10|AMQP connection" env:"AMQP"`
	UseIM bool   `json:"use_im" flag:"use_im|false|Use IM handlers" env:"USE_IM"`
	// QueueType of the node's own event queues: quorum or classic
	QueueType string `json:"queue_type" flag:"amqp_queue_type|classic|AMQP type of node event queues: quorum / classic" env:"AMQP_QUEUE_TYPE"`
}

type ServerSettings struct {
	Address string `json:"address" flag:"grpc_addr||GRPC host" env:"GRPC_ADDR"`
	Port    int    `json:"port" flag:"grpc_port|0|GRPC port" env:"GRPC_PORT"`
	Network string `json:"network" flag:"grpc_network|tcp|GRPC network" env:"GRPC_NETWORK"`
}

type DiscoverySettings struct {
	Url string `json:"url" flag:"consul|172.0.0.1:8500|Host to consul" env:"CONSUL"`
}

type QueueSettings struct {
	WaitChannelClose  bool          `json:"wait_channel_close" flag:"wait_channel_close|0|Wait channel close" env:"WAIT_CHANNEL_CLOSE"`
	EnableOmnichannel bool          `json:"enable_omnichannel" flag:"enable_omnichannel|0|Set enabled omnichannel" env:"ENABLE_OMNICHANNEL"`
	BridgeSleep       time.Duration `json:"before_bridge_sleep" flag:"before_bridge_sleep|200ms|Before bridge sleep time" env:"BEFORE_BRIDGE_SLEEP"`
	PollingInterval   time.Duration `json:"polling_interval" flag:"polling_interval|500ms|Polling distribute interval (default 500ms)" env:"POLLING_INTERVAL"`
}

// EmailSettings configures Email distribution.
type EmailSettings struct {
	EmailDistribution              bool          `json:"email_distribution" flag:"email_distribution|0|Assign Inbound Email Queue attempts to agents" env:"EMAIL_DISTRIBUTION"`
	EmailDistributionQueueBatch    int           `json:"email_distribution_queue_batch" flag:"email_distribution_queue_batch|50|Maximum Email assignments per queue in one cycle" env:"EMAIL_DISTRIBUTION_QUEUE_BATCH"`
	EmailLifecycle                 bool          `json:"email_lifecycle" flag:"email_lifecycle|0|Run the Email lifecycle watcher of auto-release and deadlines" env:"EMAIL_LIFECYCLE"`
	EmailLifecycleInterval         time.Duration `json:"email_lifecycle_interval" flag:"email_lifecycle_interval|1s|Email lifecycle watcher polling interval" env:"EMAIL_LIFECYCLE_INTERVAL"`
	EmailLifecycleBatch            int           `json:"email_lifecycle_batch" flag:"email_lifecycle_batch|100|Maximum due Email attempts of each kind in one cycle" env:"EMAIL_LIFECYCLE_BATCH"`
	EmailLifecycleLockTimeout      time.Duration `json:"email_lifecycle_lock_timeout" flag:"email_lifecycle_lock_timeout|1s|Lock timeout of an Email lifecycle cycle" env:"EMAIL_LIFECYCLE_LOCK_TIMEOUT"`
	EmailLifecycleStatementTimeout time.Duration `json:"email_lifecycle_statement_timeout" flag:"email_lifecycle_statement_timeout|10s|Statement timeout of an Email lifecycle cycle" env:"EMAIL_LIFECYCLE_STATEMENT_TIMEOUT"`
	EmailCommandLockTimeout        time.Duration `json:"email_command_lock_timeout" flag:"email_command_lock_timeout|1s|Lock timeout of an Email attempt command" env:"EMAIL_COMMAND_LOCK_TIMEOUT"`

	// Snapshots of Email attempts for email-service.
	EmailAttemptPublisher               bool          `json:"email_attempt_publisher" flag:"email_attempt_publisher|0|Publish Email attempt snapshots to email-service" env:"EMAIL_ATTEMPT_PUBLISHER"`
	EmailAttemptPublisherInterval       time.Duration `json:"email_attempt_publisher_interval" flag:"email_attempt_publisher_interval|1s|Email snapshot publisher polling interval" env:"EMAIL_ATTEMPT_PUBLISHER_INTERVAL"`
	EmailAttemptPublisherBatch          int           `json:"email_attempt_publisher_batch" flag:"email_attempt_publisher_batch|100|Maximum Email snapshots claimed in one cycle" env:"EMAIL_ATTEMPT_PUBLISHER_BATCH"`
	EmailAttemptPublisherLease          time.Duration `json:"email_attempt_publisher_lease" flag:"email_attempt_publisher_lease|30s|Lease of claimed Email snapshots" env:"EMAIL_ATTEMPT_PUBLISHER_LEASE"`
	EmailAttemptPublisherConfirmTimeout time.Duration `json:"email_attempt_publisher_confirm_timeout" flag:"email_attempt_publisher_confirm_timeout|5s|Broker confirm timeout of an Email snapshot" env:"EMAIL_ATTEMPT_PUBLISHER_CONFIRM_TIMEOUT"`
	EmailAttemptOutboxRetention         time.Duration `json:"email_attempt_outbox_retention" flag:"email_attempt_outbox_retention|168h|Age of published Email snapshots without a command to delete" env:"EMAIL_ATTEMPT_OUTBOX_RETENTION"`
	EmailAttemptOutboxCommandRetention  time.Duration `json:"email_attempt_outbox_command_retention" flag:"email_attempt_outbox_command_retention|720h|Age of published Email snapshots of commands to delete; at least 24h" env:"EMAIL_ATTEMPT_OUTBOX_COMMAND_RETENTION"`
}

type Config struct {
	DiscoverySettings    DiscoverySettings    `json:"discovery_settings"`
	QueueSettings        QueueSettings        `json:"queue_settings"`
	EmailSettings        EmailSettings        `json:"email_settings"`
	ServiceSettings      ServiceSettings      `json:"service_settings"`
	ServerSettings       ServerSettings       `json:"server_settings"`
	SqlSettings          SqlSettings          `json:"sql_settings"`
	MessageQueueSettings MessageQueueSettings `json:"message_queue_settings"`
	CallSettings         CallSettings         `json:"call_settings"`
	Log                  LogSettings          `json:"log_settings"`
	Dev                  bool                 `json:"dev" flag:"dev|false|Dev mode" env:"DEV"`
	Tls                  TLSConfig            `json:"tls"`
	Health               HealthSettings       `json:"health"`
}

type HealthSettings struct {
	Address      string `json:"address" flag:"health_address||Health probe server address (/livez, /readyz, /healthz); empty disables it" env:"HEALTH_ADDRESS"`
	StartTimeout int    `json:"start_timeout" flag:"health_start_timeout|60|Must stay under unit's TimeoutStartSec. Seconds before sd_notify reports READY=1 regardless of check state" env:"HEALTH_START_TIMEOUT"`
	StopTimeout  int    `json:"stop_timeout" flag:"health_stop_timeout|12|Must exceed DrainHold and fit inside TimeoutStopSec. Seconds budget for readiness drain on shutdown" env:"HEALTH_STOP_TIMEOUT"`
}

type TLSConfig struct {
	CAPath   string `json:"ca" flag:"service.conn.client.ca||Client CA certificate path" env:"SERVICE_CONN_CLIENT_CA"`
	KeyPath  string `json:"key" flag:"service.conn.client.key||Client certificate key path" env:"SERVICE_CONN_CLIENT_KEY"`
	CertPath string `json:"cert" flag:"service.conn.client.cert||Client certificate path" env:"SERVICE_CONN_CLIENT_CERT"`
}
