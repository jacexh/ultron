package mqtt_test

// These tests need no broker: the Attackers work on a fake mqtt.Client
// given with WithClient. The connections of a Connector are tested in
// connector_test.go, against a stand-in for a broker.

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"
	"github.com/jacexh/ultron/attacker/mqtt/v3"
	"github.com/jacexh/ultron/v3"
)

// token is a paho.Token that completes when done is closed, with err.
type token struct {
	done chan struct{}
	err  error
}

func doneToken(err error) *token {
	t := &token{done: make(chan struct{}), err: err}
	close(t.done)
	return t
}

func (t *token) Wait() bool                     { <-t.done; return true }
func (t *token) WaitTimeout(time.Duration) bool { return t.Wait() }
func (t *token) Done() <-chan struct{}          { return t.done }
func (t *token) Error() error                   { return t.err }

type publication struct {
	topic    string
	qos      byte
	retained bool
	payload  interface{}
}

type subscription struct {
	topic   string
	qos     byte
	handler paho.MessageHandler
}

// fakeClient records what is published and subscribed, and answers with
// reply. Other methods of paho.Client are not used by the Attackers.
type fakeClient struct {
	paho.Client
	reply func() paho.Token

	mu            sync.Mutex
	publications  []publication
	subscriptions []subscription
}

func newFakeClient(err error) *fakeClient {
	return &fakeClient{reply: func() paho.Token { return doneToken(err) }}
}

func (c *fakeClient) Publish(topic string, qos byte, retained bool, payload interface{}) paho.Token {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.publications = append(c.publications, publication{topic, qos, retained, payload})
	return c.reply()
}

func (c *fakeClient) Subscribe(topic string, qos byte, handler paho.MessageHandler) paho.Token {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.subscriptions = append(c.subscriptions, subscription{topic, qos, handler})
	return c.reply()
}

func publisher(client paho.Client, opts ...mqtt.MQTTAttackerOption) *mqtt.MQTTPublishers {
	return mqtt.NewMQTTPublishers("telemetry", append([]mqtt.MQTTAttackerOption{
		mqtt.WithClient(client),
		mqtt.WithTopicSelector(mqtt.SingleTopic("devices/1")),
		mqtt.WithPayloadGenerator(func(context.Context) interface{} { return "42" }),
	}, opts...)...)
}

func TestPublisherPublishesTheGeneratedPayload(t *testing.T) {
	client := newFakeClient(nil)
	pub := publisher(client, mqtt.WithQOS(1), mqtt.WithRetained(true))
	if pub.Name() != "publisher: telemetry" || pub.Role() != "publisher" {
		t.Errorf("Name, Role = %q, %q", pub.Name(), pub.Role())
	}
	if err := pub.Fire(context.Background()); err != nil {
		t.Fatalf("Fire: %v", err)
	}
	want := publication{topic: "devices/1", qos: 1, retained: true, payload: "42"}
	if len(client.publications) != 1 || client.publications[0] != want {
		t.Errorf("publications = %+v, want %+v", client.publications, want)
	}
}

func TestPublisherFailsWithTheErrorOfThePublication(t *testing.T) {
	refused := errors.New("not authorized")
	if err := publisher(newFakeClient(refused)).Fire(context.Background()); !errors.Is(err, refused) {
		t.Errorf("err = %v, want %v", err, refused)
	}
}

func TestPublisherStopsWaitingWhenTheAttackIsCancelled(t *testing.T) {
	client := &fakeClient{reply: func() paho.Token { return &token{done: make(chan struct{})} }} // never acknowledged
	pub := publisher(client)

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(10*time.Millisecond, cancel)
	if err := pub.Fire(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

func TestSubscriberSubscribesWithItsHandler(t *testing.T) {
	client := newFakeClient(nil)
	var handled bool
	sub := mqtt.NewMQTTSubscribers("commands",
		mqtt.WithClient(client),
		mqtt.WithTopicSelector(mqtt.SingleTopic("devices/1/commands")),
		mqtt.WithQOS(2),
		mqtt.WithMessageHandler(func(paho.Client, paho.Message) { handled = true }),
	)
	if sub.Name() != "subscriber: commands" || sub.Role() != "subscriber" {
		t.Errorf("Name, Role = %q, %q", sub.Name(), sub.Role())
	}
	if err := sub.Fire(context.Background()); err != nil {
		t.Fatalf("Fire: %v", err)
	}
	if len(client.subscriptions) != 1 {
		t.Fatalf("subscriptions = %+v, want one", client.subscriptions)
	}
	s := client.subscriptions[0]
	if s.topic != "devices/1/commands" || s.qos != 2 || s.handler == nil {
		t.Errorf("subscription = %+v, want devices/1/commands at QoS 2 with the handler", s)
	}
	s.handler(client, nil)
	if !handled {
		t.Error("the subscription does not use the message handler")
	}
}

func TestRoundTripTopicsTakesTheTopicsInTurn(t *testing.T) {
	next := mqtt.RoundTripTopics("a", "b", "c")
	var got []string
	for range 4 {
		got = append(got, next(nil))
	}
	if want := []string{"a", "b", "c", "a"}; !slices.Equal(got, want) {
		t.Errorf("topics = %v, want %v", got, want)
	}
}

func TestWithoutTopicsTheAttackFails(t *testing.T) {
	client := newFakeClient(nil)
	if err := publisher(client, mqtt.WithTopicSelector(mqtt.RoundTripTopics())).Fire(context.Background()); err == nil {
		t.Error("a publisher without topics published")
	}
	sub := mqtt.NewMQTTSubscribers("commands", mqtt.WithClient(client), mqtt.WithTopicSelector(mqtt.RoundTripTopics()))
	if err := sub.Fire(context.Background()); err == nil {
		t.Error("a subscriber without topics subscribed")
	}
	if len(client.publications)+len(client.subscriptions) != 0 {
		t.Errorf("sent %d publications and %d subscriptions without a topic", len(client.publications), len(client.subscriptions))
	}
}

func TestPublishersInARun(t *testing.T) {
	client := newFakeClient(nil)
	mix := ultron.NewMix()
	mix.Add(publisher(client), 1)
	plan := ultron.NewPlan("mqtt")
	plan.AddStages(ultron.Stage{Load: ultron.ClosedModel{Concurrency: 2, ThinkTime: time.Millisecond}, Exit: ultron.ExitAfterAttacks(10)})

	report, err := ultron.Run(t.Context(), plan, ultron.WithMix(mix), ultron.WithReportInterval(10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	row := report.Stages[0].Steady.Attackers[0]
	if row.Name != "publisher: telemetry" || row.Attacks < 10 || row.Failures != 0 {
		t.Errorf("row %q: %d Attacks, %d Failures; want at least 10, all successful", row.Name, row.Attacks, row.Failures)
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	if uint64(len(client.publications)) < row.Attacks {
		t.Errorf("%d publications for %d Attacks", len(client.publications), row.Attacks)
	}
}
