package mqtt

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"
)

const qos = 1

type Message struct {
	Topic    string
	Payload  []byte
	Retained bool
}

type Handler func(Message)

// Client is the MQTT surface used by the controller.
type Client interface {
	Publish(topic string, retain bool, payload string) error
	// Subscribe registers a handler; subscriptions are restored on reconnect.
	Subscribe(topic string, h Handler)
	// OnConnect registers a callback run after every (re)connection.
	OnConnect(fn func())
}

type Options struct {
	Broker      string
	Username    string
	Password    string
	ClientID    string
	WillTopic   string
	WillPayload string
}

type PahoClient struct {
	c      paho.Client
	log    *slog.Logger
	mu     sync.Mutex
	subs   map[string]Handler
	onConn []func()
}

func New(o Options, log *slog.Logger) *PahoClient {
	pc := &PahoClient{log: log, subs: map[string]Handler{}}
	opts := paho.NewClientOptions().
		AddBroker(o.Broker).
		SetClientID(o.ClientID).
		SetUsername(o.Username).
		SetPassword(o.Password).
		SetCleanSession(true).
		SetAutoReconnect(true).
		SetConnectRetry(true).
		SetConnectRetryInterval(5 * time.Second).
		SetKeepAlive(30 * time.Second).
		SetOrderMatters(true)
	if o.WillTopic != "" {
		opts.SetBinaryWill(o.WillTopic, []byte(o.WillPayload), qos, true)
	}
	opts.SetOnConnectHandler(func(paho.Client) {
		log.Info("mqtt connected", "broker", o.Broker)
		pc.mu.Lock()
		subs := make(map[string]Handler, len(pc.subs))
		for t, h := range pc.subs {
			subs[t] = h
		}
		cbs := append([]func(){}, pc.onConn...)
		pc.mu.Unlock()
		for t, h := range subs {
			pc.subscribe(t, h)
		}
		// Callbacks may publish synchronously, so they must not run on the
		// paho dispatch goroutine.
		go func() {
			for _, fn := range cbs {
				fn()
			}
		}()
	})
	opts.SetConnectionLostHandler(func(_ paho.Client, err error) {
		log.Warn("mqtt connection lost", "err", err)
	})
	pc.c = paho.NewClient(opts)
	return pc
}

// Connect starts connecting in the background and returns immediately;
// connection retries are handled by paho.
func (p *PahoClient) Connect() {
	p.c.Connect()
}

func (p *PahoClient) Close(statusTopic, offlinePayload string) {
	if p.c.IsConnected() && statusTopic != "" {
		_ = p.Publish(statusTopic, true, offlinePayload)
	}
	p.c.Disconnect(500)
}

func (p *PahoClient) OnConnect(fn func()) {
	p.mu.Lock()
	p.onConn = append(p.onConn, fn)
	p.mu.Unlock()
}

func (p *PahoClient) Subscribe(topic string, h Handler) {
	p.mu.Lock()
	p.subs[topic] = h
	p.mu.Unlock()
	if p.c.IsConnectionOpen() {
		p.subscribe(topic, h)
	}
}

func (p *PahoClient) subscribe(topic string, h Handler) {
	tok := p.c.Subscribe(topic, qos, func(_ paho.Client, m paho.Message) {
		h(Message{Topic: m.Topic(), Payload: m.Payload(), Retained: m.Retained()})
	})
	go func() {
		if tok.Wait() && tok.Error() != nil {
			p.log.Error("mqtt subscribe failed", "topic", topic, "err", tok.Error())
		}
	}()
}

func (p *PahoClient) Publish(topic string, retain bool, payload string) error {
	if !p.c.IsConnectionOpen() {
		return fmt.Errorf("mqtt not connected")
	}
	tok := p.c.Publish(topic, qos, retain, payload)
	if !tok.WaitTimeout(5 * time.Second) {
		return fmt.Errorf("publish %s: timeout", topic)
	}
	return tok.Error()
}

// WaitConnected blocks until connected or the context ends.
func (p *PahoClient) WaitConnected(ctx context.Context) bool {
	for !p.c.IsConnectionOpen() {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(200 * time.Millisecond):
		}
	}
	return true
}
