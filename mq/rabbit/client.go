package rabbit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/webitel/webitel-go-kit/pkg/logging/redact"
	"github.com/webitel/wlog"

	"github.com/webitel/call_center/model"
	"github.com/webitel/call_center/mq"
)

const (
	MAX_ATTEMPTS_CONNECT = 100
	RECONNECT_SEC        = 5

	// ENQUEUE_TIMEOUT is how long the listener waits for a consumer that stopped draining
	// its queue. It is paid once per stall, not per message: this runs on the only
	// goroutine that reads AMQP deliveries, so a repeated wait would stop every stream -
	// a stuck chat consumer would take call events down with it.
	ENQUEUE_TIMEOUT = time.Second * 2

	// CALL_EVENT_LAG_WARN is the delay between FreeSWITCH creating a call event and this
	// node reading it from AMQP above which the lag is logged as a warning. It measures FS
	// publish plus RabbitMQ delivery and includes the clock offset between FS and this node.
	CALL_EVENT_LAG_WARN = 500

	QUEUE_TYPE_QUORUM  = "quorum"
	QUEUE_TYPE_CLASSIC = "classic"
)

const (
	EXIT_DECLARE_EXCHANGE = 110
)

var (
	errConnectionClosed = errors.New("amqp: connection is closed")
	errChannelClosed    = errors.New("amqp: channel is closed")
)

type AMQP struct {
	settings           *model.MessageQueueSettings
	connection         atomic.Pointer[amqp.Connection]
	channel            atomic.Pointer[amqp.Channel]
	errorChan          chan *amqp.Error
	stop               chan struct{}
	stopped            chan struct{}
	delivery           <-chan amqp.Delivery
	queue              amqp.Queue
	nodeName           string
	connectionAttempts int
	callEvent          chan model.CallActionData
	chatEvent          chan model.ChatEvent
	imEvent            chan model.IMMessage
	systemSettingEvent chan model.SystemSettingEvent
	queueEvent         mq.QueueEvent
	log                *wlog.Logger

	callStalled          atomic.Bool
	chatStalled          atomic.Bool
	imStalled            atomic.Bool
	systemSettingStalled atomic.Bool
}

type BotGrantedMessageAgent struct {
	MemberId string `json:"member_id"`
}
type BotGrantedMessage struct {
	ThreadId     string                   `json:"thread_id"`
	DomainId     int64                    `json:"domain_id"`
	MemberId     string                   `json:"member_id"`
	Position     int                      `json:"position"`
	Reason       string                   `json:"reason"`
	NextMemberId string                   `json:"next_member_id"`
	Sub          *int64                   `json:"sub"`
	Agents       []BotGrantedMessageAgent `json:"agents"`
	OccurredAt   string                   `json:"occurred_at"`
}

type BotReleasedMessage struct {
	ThreadId string `json:"thread_id"`
	DomainId int64  `json:"domain_id"`
	MemberId string `json:"member_id"`
	Reason   string `json:"reason"`
}

func NewRabbitMQ(settings model.MessageQueueSettings, nodeName string, log *wlog.Logger) mq.LayeredMQLayer {
	mq_ := &AMQP{
		settings:  &settings,
		errorChan: make(chan *amqp.Error, 1),
		stop:      make(chan struct{}),
		stopped:   make(chan struct{}),
		callEvent: make(chan model.CallActionData, 100),
		chatEvent: make(chan model.ChatEvent, 100),
		imEvent:   make(chan model.IMMessage, 100),
		nodeName:  nodeName,

		systemSettingEvent: make(chan model.SystemSettingEvent, 100),
		log: log.With(
			wlog.Namespace("context"),
			wlog.String("protocol", "amqp"),
			wlog.String("name", "rabbit"),
		),
	}
	switch settings.QueueType {
	case QUEUE_TYPE_QUORUM, QUEUE_TYPE_CLASSIC:
	default:
		mq_.log.Warn(fmt.Sprintf("unknown amqp queue type \"%s\", use %s", settings.QueueType, QUEUE_TYPE_QUORUM))
		mq_.settings.QueueType = QUEUE_TYPE_QUORUM
	}
	mq_.queueEvent = NewQueueMQ(mq_)
	mq_.initConnection()
	go mq_.listen()
	return mq_
}

func (a *AMQP) Ping(context.Context) error {
	conn := a.connection.Load()
	if conn == nil || conn.IsClosed() {
		return errConnectionClosed
	}

	ch := a.channel.Load()
	if ch == nil || ch.IsClosed() {
		return errChannelClosed
	}

	return nil
}

func (a *AMQP) QueueEvent() mq.QueueEvent {
	return a.queueEvent
}

func (a *AMQP) listen() {
	defer func() {
		a.log.Info("close amqp listener")
		close(a.stopped)
	}()
	a.log.Info("start amqp listener")

	for {
		select {
		case m := <-a.delivery:
			a.readMessage(&m)

		case err, ok := <-a.errorChan:
			if !ok {
				break
			}
			a.log.Error(fmt.Sprintf("amqp connection receive error: %s", err.Error()),
				wlog.Err(err),
			)
			a.initConnection()
		case <-a.stop:
			a.log.Debug("listener call received stop signal")
			return
		}
	}
}

func (a *AMQP) readMessage(msg *amqp.Delivery) {
	// fmt.Println(string(msg.Body))
	log := a.log.With(
		wlog.String("exchange", msg.Exchange),
		wlog.String("routing", msg.RoutingKey),
	)
	switch msg.Exchange {
	case model.CallExchange:
		var ev model.CallActionData
		err := json.Unmarshal(msg.Body, &ev)
		if err != nil {
			log.Error(fmt.Sprintf("%s :\n%s", err.Error(), string(msg.Body)),
				wlog.Err(err),
			)
			return
		}
		if ev.Event == "heartbeat" {
			return // TODO
		}
		if ev.Timestamp > 0 {
			lag := model.GetMillis() - ev.Timestamp
			lagLog := log.Debug
			if lag >= CALL_EVENT_LAG_WARN {
				lagLog = log.Warn
			}
			lagLog(fmt.Sprintf("call %s event %s received with lag %dms", ev.Id, ev.Event, lag),
				wlog.String("call_id", ev.Id),
				wlog.String("event", ev.Event),
				wlog.Int64("lag_ms", lag),
			)
		}
		enqueue(a, a.callEvent, &a.callStalled, ev, "call")

	case model.ChatExchange:
		a.readChatEvent(msg.Body, msg.RoutingKey, log)

	case model.EventExchange:
		ev, err := model.NewSystemSettingEventFromRoutingKey(msg.RoutingKey)
		if err != nil {
			log.Error(err.Error(), wlog.Err(err))

			return
		}

		enqueue(a, a.systemSettingEvent, &a.systemSettingStalled, ev, "system_setting")

	default:
		log.Error(fmt.Sprintf("no handler for message %s", string(msg.Body)))

	}
}

func (a *AMQP) readChatEvent(data []byte, rk string, log *wlog.Logger) {
	rks := strings.Split(rk, ".")
	if len(rks) != 4 {
		log.Error(fmt.Sprintf("event %s: bad rk format", rk))
		return
	}

	domainId, err := strconv.Atoi(rks[2])
	if err != nil {
		log.Error(fmt.Sprintf("event %s: bad domainId", rk),
			wlog.Err(err),
		)
		return
	}

	userId, err := strconv.Atoi(rks[3])
	if err != nil {
		log.Error(fmt.Sprintf("event %s: bad userId", rk),
			wlog.Err(err),
		)
		return
	}

	var body map[string]any

	if err = json.Unmarshal(data, &body); err != nil {
		log.Error(fmt.Sprintf("event %s: error json unmarshal %s", rk, err.Error()),
			wlog.Err(err),
		)
		return
	}

	enqueue(a, a.chatEvent, &a.chatStalled, model.ChatEvent{
		Name:     rks[1],
		DomainId: int64(domainId),
		UserId:   int64(userId),

		Data: body,
	}, "chat")
}

// enqueue hands a message to an internal consumer queue without ever letting a consumer
// wedge the listener. The listener is the single reader of AMQP deliveries, so blocking
// it stops every stream at once - which is strictly worse than losing one message of one
// stream. A stalled queue is waited on once, then skipped until it starts draining again.
func enqueue[T any](a *AMQP, ch chan T, stalled *atomic.Bool, msg T, name string) {
	select {
	case ch <- msg:
		if stalled.CompareAndSwap(true, false) {
			a.log.Info(fmt.Sprintf("%s consumer is reading again", name),
				wlog.String("buffer", name),
			)
		}
		return
	default:
	}

	if stalled.Load() {
		a.log.Error(fmt.Sprintf("%s event dropped: consumer is still not reading", name),
			wlog.String("buffer", name),
		)
		return
	}

	a.log.Warn(fmt.Sprintf("%s event buffer is full (%d), waiting for the consumer", name, cap(ch)),
		wlog.String("buffer", name),
	)

	timer := time.NewTimer(ENQUEUE_TIMEOUT)
	defer timer.Stop()

	select {
	case ch <- msg:
	case <-timer.C:
		stalled.Store(true)
		a.log.Error(fmt.Sprintf("%s event dropped: consumer read nothing in %s, skipping this stream until it recovers", name, ENQUEUE_TIMEOUT),
			wlog.String("buffer", name),
		)
	}
}

func (a *AMQP) initConnection() {
	var err error

	if a.connectionAttempts >= MAX_ATTEMPTS_CONNECT {
		a.log.Critical(fmt.Sprintf("Failed to open AMQP connection..."))
		time.Sleep(time.Second)
		os.Exit(1)
	}
	a.connectionAttempts++
	var conn *amqp.Connection
	conn, err = amqp.Dial(a.settings.Url)
	a.connection.Store(conn)
	if err != nil {
		a.log.Critical(fmt.Sprintf("Failed to open AMQP connection to err:%v", err.Error()))
		time.Sleep(time.Second * RECONNECT_SEC)
		a.initConnection()
	} else {
		a.connectionAttempts = 0
		var ch *amqp.Channel
		ch, err = conn.Channel()
		a.channel.Store(ch)

		if err != nil {
			a.log.Critical(fmt.Sprintf("Failed to open AMQP channel to err:%v", err.Error()))
			time.Sleep(time.Second)
			os.Exit(1)
		} else {
			a.initExchange()
			if err = a.connect(); err != nil {
				panic(err.Error())
			}
			a.errorChan = make(chan *amqp.Error, 1)
			ch.NotifyClose(a.errorChan)
			if a.settings.UseIM {
				a.subscribeIM()
			}
		}
	}
}

// nodeQueueArgs are the arguments of the queues this node declares for itself.
func (a *AMQP) nodeQueueArgs() amqp.Table {
	return amqp.Table{
		"x-queue-type": a.settings.QueueType,
		"x-expires":    10000, // delete after 10s
	}
}

// nodeQueueName keeps the quorum name unchanged and gives other types their own name:
// redeclaring an existing queue with another type fails, and the old queue of this node
// may still live for x-expires after a restart.
func (a *AMQP) nodeQueueName() string {
	name := fmt.Sprintf("callcenter.%s", a.nodeName)
	if a.settings.QueueType != QUEUE_TYPE_QUORUM {
		name += "." + a.settings.QueueType
	}
	return name
}

func (a *AMQP) connect() error {
	var err error
	ch := a.channel.Load()
	a.queue, err = ch.QueueDeclare(
		a.nodeQueueName(),
		true,
		false,
		false,
		false,
		a.nodeQueueArgs(),
	)
	if err != nil {
		return err
	}

	a.delivery, err = ch.Consume(
		a.queue.Name,
		model.NewId(),
		true,
		true,
		false,
		false,
		nil,
	)
	if err != nil {
		return err
	}

	err = ch.QueueBind(a.queue.Name, "#", model.ChatExchange, true, nil)
	if err != nil {
		return err
	}

	err = ch.QueueBind(a.queue.Name, fmt.Sprintf("%s.%s.#", model.SystemSettingsObjectName, model.SysNameRecordAllCalls),
		model.EventExchange, true, nil)
	if err != nil {
		return err
	}

	return ch.QueueBind(a.queue.Name, fmt.Sprintf(model.CallRoutingTemplate, a.nodeName), model.CallExchange, true, nil)
}

func (a *AMQP) initExchange() {
	err := a.channel.Load().ExchangeDeclare(
		model.CallCenterExchange,
		"topic",
		true,
		false,
		false,
		false,
		nil,
	)
	if err == nil {
		err = a.channel.Load().ExchangeDeclare(
			model.EventExchange,
			"topic",
			true,
			false,
			false,
			false,
			nil,
		)
	}

	if err != nil {
		a.log.Critical(fmt.Sprintf("Failed to declare AMQP exchange to err:%v", err.Error()),
			wlog.Err(err),
		)
		time.Sleep(time.Second)
		os.Exit(EXIT_DECLARE_EXCHANGE)
	}
}

func (a *AMQP) subscribeIM() {
	imQueueName := fmt.Sprintf("%s.%s.any", model.IMQueueNamePrefix, model.NewId()[0:8])

	ch := a.channel.Load()

	imQueue, err := ch.QueueDeclare(
		imQueueName,
		true,
		false,
		false,
		true,
		a.nodeQueueArgs(),
	)
	if err != nil {
		wlog.Critical(fmt.Sprintf("Failed to declare AMQP queue %v to err:%v", imQueueName, err.Error()))
		time.Sleep(time.Second)
		os.Exit(1)
	} else {
		wlog.Debug(fmt.Sprintf("Success declare queue %v connected consumers %v", imQueue.Name, imQueue.Consumers))
	}

	if err = ch.QueueBind(imQueue.Name, "#", model.IMExchange, true, nil); err != nil {
		wlog.Critical(fmt.Sprintf("Error binding queue %s to %s: %s", imQueue.Name, model.IMExchange, err.Error()))
		time.Sleep(time.Second)
		os.Exit(1)
	}

	msgs, err := ch.Consume(
		imQueue.Name,
		"",
		false,
		false,
		false,
		false,
		nil,
	)
	if err != nil {
		wlog.Critical(fmt.Sprintf("Error create consume for queue %s: %s", imQueue.Name, err.Error()))
		time.Sleep(time.Second)
		os.Exit(1)
	}

	if err = ch.QueueBind(imQueue.Name, "im_thread.*.bot.control.#", "im_message.events", true, nil); err != nil {
		wlog.Critical("[AMQP] during binding IM queue to message exchange", wlog.String("queue", imQueue.Name), wlog.String("exchange", model.IMExchange), wlog.Err(err))
		panic("error during binding IM queue to message exchange")
	}

	go func() {
		for m := range msgs {
			switch m.Exchange {
			case model.IMExchange:
				var data model.IMMessageWrapper
				json.Unmarshal(m.Body, &data)
				if data.Echo {
					continue
				}
				enqueue(a, a.imEvent, &a.imStalled, data.Message, "im")

			case "im_message.events":

				switch {
				case strings.HasPrefix(m.RoutingKey, "im_thread.") && strings.HasSuffix(m.RoutingKey, ".bot.control.granted.v1"):
					var grm BotGrantedMessage
					if err := json.Unmarshal(m.Body, &grm); err != nil {
						wlog.Warn(fmt.Sprintf("unable to parse bot control granted event: %s", err.Error()))

						break
					}

					if grm.Reason == "transfer" && len(grm.Agents) != 0 {
						a.imEvent <- model.IMMessage{
							ThreadID: grm.ThreadId,
							DomainID: int(grm.DomainId),
							System: &model.IMSystem{
								Type: grm.Reason,
								Metadata: model.IMSystemMetadata{
									TransferredMemberId: grm.Agents[0].MemberId,
								},
							},
						}

						break
					}

					msg := model.IMMessage{
						ThreadID: grm.ThreadId,
						DomainID: int(grm.DomainId),
						System:   &model.IMSystem{Type: model.IMSystemTypeBotControlGranted},
					}

					enqueue(a, a.imEvent, &a.imStalled, msg, "im")

				case strings.HasPrefix(m.RoutingKey, "im_thread.") && strings.HasSuffix(m.RoutingKey, ".bot.control.released.v1"):
					var rel BotReleasedMessage
					if err := json.Unmarshal(m.Body, &rel); err != nil {
						wlog.Warn(fmt.Sprintf("unable to parse bot control released event: %s", err.Error()))

						break
					}

					msg := model.IMMessage{
						ThreadID: rel.ThreadId,
						DomainID: int(rel.DomainId),
						System:   &model.IMSystem{Type: model.IMSystemTypeBotControlReleased},
					}

					enqueue(a, a.imEvent, &a.imStalled, msg, "im")
				}

			default:
				wlog.Warn(fmt.Sprintf("unable to parse event, not found exchange %s", m.Exchange))
			}

			m.Ack(false)
		}
	}()
}

func (a *AMQP) Close() {
	a.log.Debug("AMQP receive stop client")
	close(a.stop)
	<-a.stopped

	if ch := a.channel.Load(); ch != nil {
		ch.Close()
		a.log.Debug("close AMQP channel")
	}

	if conn := a.connection.Load(); conn != nil {
		conn.Close()
		a.log.Debug("close AMQP connection")
	}
}

func (a *AMQP) SendJSON(key string, data []byte) *model.AppError {
	return a.publish(key, data, redact.JSON(data))
}

func (a *AMQP) sendEvent(key string, e mq.E) *model.AppError {
	return a.publish(key, []byte(e.ToJSON()), redact.Struct(e))
}

// publish sends data, body is what the log shows of it.
func (a *AMQP) publish(key string, data []byte, body redact.Lazy) *model.AppError {
	// todo, check connection
	a.log.Debug("publish "+key,
		wlog.String("routing", key),
		wlog.String("exchange", model.CallCenterExchange),
		wlog.Any("body", body),
	)
	err := a.channel.Load().Publish(
		model.CallCenterExchange,
		key,
		false,
		false,
		amqp.Publishing{
			ContentType: "text/json",
			Body:        data,
		},
	)
	if err != nil {
		return model.NewAppError("SendJSON", "mq.send_json.app_error", nil, err.Error(),
			http.StatusInternalServerError)
	}
	return nil
}

func (a *AMQP) ConsumeCallEvent() <-chan model.CallActionData {
	return a.callEvent
}

func (a *AMQP) ConsumeChatEvent() <-chan model.ChatEvent {
	return a.chatEvent
}

func (a *AMQP) ConsumeSystemSettingEvent() <-chan model.SystemSettingEvent {
	return a.systemSettingEvent
}

func (a *AMQP) ConsumeIMEvent() <-chan model.IMMessage {
	return a.imEvent
}
