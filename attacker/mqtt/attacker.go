// Package mqtt has Attackers that publish and subscribe over MQTT, on paho.
//
// Each Virtual User has its own connection to the broker, described by a
// Connector: the Virtual User connects in its first Attack, keeps the
// connection for the Run and disconnects when it is discarded. The time it
// takes to connect is not part of the Attack; only when the Attackers of a
// Mix use several Connectors does a Virtual User connect to the second one
// and those after within an Attack. Connecting is still bound by the ctx of
// the Attack that does it: with ultron.Plan.SetAttackTimeout, allow for the
// time a connection takes, or no Virtual User ever connects. To put every Virtual User on
// one connection instead, hand the Attackers a connected client with
// WithClient.
package mqtt

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync/atomic"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/google/uuid"
	"github.com/jacexh/ultron/v3"
)

type (
	MQTTPublishers struct {
		name          string
		topicSelector TopicSelector
		qos           byte
		retained      bool
		generator     PayloadGenerator
		source        clientSource
	}

	MQTTSubscribers struct {
		name          string
		topicSelector TopicSelector
		qos           byte
		source        clientSource
		handler       mqtt.MessageHandler
	}

	MQTTAttacker interface {
		Role() string
		ultron.Attacker
	}

	// Connector gives each Virtual User its own connection to the broker.
	// Attackers that share a Connector share the connection of the Virtual
	// User: a publisher and a subscriber of one Mix act as one device.
	Connector struct {
		opts mqtt.ClientOptions
	}

	TopicSelector func(mqtt.Client) string

	PayloadGenerator func(context.Context) interface{}

	// clientSource is where an Attacker takes the client of an Attack from:
	// the Connector, or the client all Virtual Users share.
	clientSource struct {
		connector *Connector
		shared    mqtt.Client
	}

	// connections are the connections of one Virtual User, one per
	// Connector it used.
	connections struct {
		clients map[*Connector]mqtt.Client
	}
)

type (
	MQTTAttackerOption func(MQTTAttacker)
)

var (
	_ MQTTAttacker = (*MQTTPublishers)(nil)
	_ MQTTAttacker = (*MQTTSubscribers)(nil)
)

func NewMQTTPublishers(name string, opts ...MQTTAttackerOption) *MQTTPublishers {
	pub := &MQTTPublishers{name: name}
	pub.Apply(opts...)
	return pub
}

func (pub *MQTTPublishers) Name() string {
	return fmt.Sprintf("%s: %s", "publisher", pub.name)
}

// Fire publishes one message and waits until it is delivered at the QoS of
// the MQTTPublishers, or until ctx ends.
func (pub *MQTTPublishers) Fire(ctx context.Context) error {
	if pub.generator == nil || pub.topicSelector == nil || !pub.source.set() {
		panic("no PayloadGenerator/TopicSelector/Connector provided")
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	client, err := pub.source.client(ctx)
	if err != nil {
		return err
	}
	topic := pub.topicSelector(client)
	if topic == "" {
		return errNoTopic
	}

	token := client.Publish(topic, pub.qos, pub.retained, pub.generator(ctx))
	select {
	case <-token.Done():
		return token.Error()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (pub *MQTTPublishers) Role() string {
	return "publisher"
}

func (pub *MQTTPublishers) Apply(opts ...MQTTAttackerOption) {
	for _, opt := range opts {
		opt(pub)
	}
}

func NewMQTTSubscribers(name string, opts ...MQTTAttackerOption) *MQTTSubscribers {
	sub := &MQTTSubscribers{name: name}
	sub.Apply(opts...)
	return sub
}

func (sub *MQTTSubscribers) Name() string {
	return fmt.Sprintf("%s: %s", "subscriber", sub.name)
}

// Fire subscribes to one topic and waits until the broker grants the
// subscription, or until ctx ends. Subscribing again to a topic the client
// already has is one more SUBSCRIBE to the broker and replaces the handler.
func (sub *MQTTSubscribers) Fire(ctx context.Context) error {
	if sub.topicSelector == nil || !sub.source.set() {
		panic("no TopicSelector/Connector provided")
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	client, err := sub.source.client(ctx)
	if err != nil {
		return err
	}
	topic := sub.topicSelector(client)
	if topic == "" {
		return errNoTopic
	}

	token := client.Subscribe(topic, sub.qos, sub.handler)
	select {
	case <-token.Done():
		if err := token.Error(); err != nil {
			return err
		}

		// issue: https://github.com/eclipse/paho.mqtt.golang/issues/380
		// return codes in SUBACK: https://www.emqx.com/en/blog/mqtt5-new-features-reason-code-and-ack
		if t, ok := token.(*mqtt.SubscribeToken); ok {
			for _, v := range t.Result() {
				if v == 0x80 {
					return errors.New("failed to subscribe topic")
				}
			}
		}
		return nil

	case <-ctx.Done():
		return ctx.Err()
	}
}

func (sub *MQTTSubscribers) Role() string {
	return "subscriber"
}

func (sub *MQTTSubscribers) Apply(opts ...MQTTAttackerOption) {
	for _, opt := range opts {
		opt(sub)
	}
}

func WithQOS(qos byte) MQTTAttackerOption {
	return func(i MQTTAttacker) {
		switch attacker := i.(type) {
		case *MQTTPublishers:
			attacker.qos = qos
		case *MQTTSubscribers:
			attacker.qos = qos
		}
	}
}

func WithPayloadGenerator(fn func(context.Context) interface{}) MQTTAttackerOption {
	return func(i MQTTAttacker) {
		if attacker, ok := i.(*MQTTPublishers); ok {
			attacker.generator = fn
		}
	}
}

// WithConnector makes the Attacker work on the connection that c gives each
// Virtual User. The Attacker then only works in a Run.
func WithConnector(c *Connector) MQTTAttackerOption {
	return withSource(clientSource{connector: c})
}

// WithClient makes the Attacker work on client for every Virtual User: use
// it to load one connection rather than one per Virtual User. The caller
// connects the client beforehand and disconnects it after the Run.
func WithClient(client mqtt.Client) MQTTAttackerOption {
	return withSource(clientSource{shared: client})
}

func withSource(src clientSource) MQTTAttackerOption {
	return func(i MQTTAttacker) {
		if !src.set() {
			return
		}
		switch attacker := i.(type) {
		case *MQTTPublishers:
			attacker.source = src
		case *MQTTSubscribers:
			attacker.source = src
		}
	}
}

func WithTopicSelector(fn TopicSelector) MQTTAttackerOption {
	return func(i MQTTAttacker) {
		switch attacker := i.(type) {
		case *MQTTPublishers:
			attacker.topicSelector = fn
		case *MQTTSubscribers:
			attacker.topicSelector = fn
		}
	}
}

func WithMessageHandler(handler mqtt.MessageHandler) MQTTAttackerOption {
	return func(m MQTTAttacker) {
		if attacker, ok := m.(*MQTTSubscribers); ok {
			attacker.handler = handler
		}
	}
}

func WithRetained(retained bool) MQTTAttackerOption {
	return func(m MQTTAttacker) {
		if attacker, ok := m.(*MQTTPublishers); ok {
			attacker.retained = retained
		}
	}
}

func SingleTopic(name string) TopicSelector {
	return func(c mqtt.Client) string {
		return name
	}
}

// RoundTripTopics takes the topics in turn, across all Virtual Users.
// Without topics the Attacks fail.
func RoundTripTopics(topics ...string) TopicSelector {
	var index atomic.Uint32
	topics = slices.Clone(topics)

	return func(c mqtt.Client) string {
		if len(topics) == 0 {
			return ""
		}
		return topics[(index.Add(1)-1)%uint32(len(topics))]
	}
}

var errNoTopic = errors.New("mqtt: the TopicSelector gave no topic")

// disconnectQuiesce is how long, in milliseconds, a connection that is
// closed waits for its work in progress.
const disconnectQuiesce = 100

// NewConnector returns a Connector that connects as opts say, to the
// brokers opts name. It keeps its own copy of opts, and gives each
// connection its own client ID: a random one, or, when opts has a client
// ID, that ID followed by the indexes of the Worker and of the Virtual User
// (see ultron.VirtualUserIndex).
//
// A connection attempt that fails is a Failure of the Attack that made it,
// and the next Attack of the Virtual User tries again: ConnectRetry is
// turned off. AutoReconnect is left as opts has it.
func NewConnector(opts *mqtt.ClientOptions) (*Connector, error) {
	if opts == nil {
		return nil, errors.New("mqtt: NewConnector: no ClientOptions")
	}
	if len(opts.Servers) == 0 {
		return nil, errors.New("mqtt: NewConnector: the ClientOptions name no broker")
	}
	c := &Connector{opts: *opts}
	c.opts.Servers = slices.Clone(opts.Servers)
	c.opts.HTTPHeaders = maps.Clone(opts.HTTPHeaders)
	c.opts.ConnectRetry = false
	return c, nil
}

// connect opens a connection for the Virtual User of ctx, within ctx.
func (c *Connector) connect(ctx context.Context) (mqtt.Client, error) {
	opts := c.opts
	if opts.ClientID == "" {
		opts.ClientID = uuid.NewString()
	} else {
		worker, _ := ultron.WorkerIndex(ctx)
		vu, _ := ultron.VirtualUserIndex(ctx)
		opts.ClientID = fmt.Sprintf("%s-%d-%d", opts.ClientID, worker, vu)
	}
	// paho has no connecting within a context: bound the attempt by the
	// deadline, and stop waiting when ctx ends.
	if deadline, ok := ctx.Deadline(); ok {
		left := time.Until(deadline)
		if left <= 0 {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		if opts.ConnectTimeout <= 0 || opts.ConnectTimeout > left {
			opts.ConnectTimeout = left
		}
	}

	client := mqtt.NewClient(&opts)
	token := client.Connect()
	select {
	case <-token.Done():
		if err := token.Error(); err != nil {
			return nil, err
		}
		return client, nil
	case <-ctx.Done():
		// The attempt goes on in paho: let go of what it ends up with.
		go func() {
			<-token.Done()
			client.Disconnect(0)
		}()
		return nil, ctx.Err()
	}
}

func (s clientSource) set() bool {
	return s.connector != nil || s.shared != nil
}

// client returns the client of the Attack ctx belongs to.
func (s clientSource) client(ctx context.Context) (mqtt.Client, error) {
	if s.shared != nil {
		return s.shared, nil
	}
	// The first Connector a Virtual User uses connects while its state is
	// created, which ultron leaves out of the Attack.
	conns, err := ultron.State(ctx, func(ctx context.Context) (*connections, error) {
		client, err := s.connector.connect(ctx)
		if err != nil {
			return nil, err
		}
		return &connections{clients: map[*Connector]mqtt.Client{s.connector: client}}, nil
	})
	if err != nil {
		return nil, err
	}
	if client, ok := conns.clients[s.connector]; ok {
		return client, nil
	}
	client, err := s.connector.connect(ctx)
	if err != nil {
		return nil, err
	}
	conns.clients[s.connector] = client
	return client, nil
}

// Close disconnects the Virtual User; ultron calls it when the Virtual User
// is discarded.
func (c *connections) Close() error {
	for _, client := range c.clients {
		client.Disconnect(disconnectQuiesce)
	}
	return nil
}
