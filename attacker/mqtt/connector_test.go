package mqtt_test

import (
	"context"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"
	"github.com/jacexh/ultron/attacker/mqtt/v3"
	"github.com/jacexh/ultron/v3"
)

// broker stands in for an MQTT broker: it accepts connections, acknowledges
// CONNECT, SUBSCRIBE and PINGREQ, takes QoS 0 publications, and counts.
type broker struct {
	ln net.Listener
	// connack is how long the broker takes to acknowledge a CONNECT; a
	// negative value means it never does.
	connack time.Duration

	accepted, open, disconnects, publications, subscriptions atomic.Int32

	mu        sync.Mutex
	clientIDs []string
}

func newBroker(t *testing.T, connack time.Duration) *broker {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b := &broker{ln: ln, connack: connack}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			b.accepted.Add(1)
			b.open.Add(1)
			go b.serve(conn)
		}
	}()
	return b
}

func (b *broker) serve(conn net.Conn) {
	defer func() {
		conn.Close()
		b.open.Add(-1)
	}()
	for {
		header := make([]byte, 1)
		if _, err := io.ReadFull(conn, header); err != nil {
			return
		}
		length, shift := 0, 0
		for {
			digit := make([]byte, 1)
			if _, err := io.ReadFull(conn, digit); err != nil {
				return
			}
			length |= int(digit[0]&0x7f) << shift
			shift += 7
			if digit[0]&0x80 == 0 {
				break
			}
		}
		packet := make([]byte, length)
		if _, err := io.ReadFull(conn, packet); err != nil {
			return
		}
		switch header[0] >> 4 {
		case 1: // CONNECT: protocol name, level, flags, keep alive, client ID
			at := 2 + int(packet[1]) + 4
			id := string(packet[at+2 : at+2+int(packet[at+1])])
			b.mu.Lock()
			b.clientIDs = append(b.clientIDs, id)
			b.mu.Unlock()
			if b.connack < 0 {
				continue
			}
			time.Sleep(b.connack)
			conn.Write([]byte{0x20, 2, 0, 0})
		case 3:
			b.publications.Add(1)
		case 8:
			b.subscriptions.Add(1)
			conn.Write([]byte{0x90, 3, packet[0], packet[1], 0})
		case 12:
			conn.Write([]byte{0xd0, 0})
		case 14:
			b.disconnects.Add(1)
			return
		}
	}
}

func (b *broker) options() *paho.ClientOptions {
	return paho.NewClientOptions().AddBroker("tcp://" + b.ln.Addr().String())
}

func (b *broker) connector(t *testing.T) *mqtt.Connector {
	t.Helper()
	c, err := mqtt.NewConnector(b.options())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// eventually waits for cond to hold.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Errorf("never happened: %s", what)
}

func connected(c *mqtt.Connector, name string) *mqtt.MQTTPublishers {
	return mqtt.NewMQTTPublishers(name,
		mqtt.WithConnector(c),
		mqtt.WithTopicSelector(mqtt.SingleTopic("devices/1")),
		mqtt.WithPayloadGenerator(func(context.Context) interface{} { return "42" }),
	)
}

func run(t *testing.T, plan *ultron.Plan, attackers ...ultron.Attacker) *ultron.Report {
	t.Helper()
	mix := ultron.NewMix()
	for _, a := range attackers {
		mix.Add(a, 1)
	}
	report, err := ultron.Run(t.Context(), plan, ultron.WithMix(mix), ultron.WithReportInterval(10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func closed(concurrency int, attacks uint64) *ultron.Plan {
	plan := ultron.NewPlan("mqtt")
	plan.AddStages(ultron.Stage{Load: ultron.ClosedModel{Concurrency: concurrency, ThinkTime: time.Millisecond}, Exit: ultron.ExitAfterAttacks(attacks)})
	return plan
}

// Each Virtual User connects once, whatever the number of its Attacks and
// of the Attackers on the Connector, and disconnects when the Run is over:
// no connection is left behind.
func TestEachVirtualUserHasOneConnectionForTheRun(t *testing.T) {
	b := newBroker(t, 0)
	c := b.connector(t)
	sub := mqtt.NewMQTTSubscribers("commands", mqtt.WithConnector(c), mqtt.WithTopicSelector(mqtt.SingleTopic("devices/1/commands")))

	const users = 5
	report := run(t, closed(users, 100), connected(c, "telemetry"), sub)
	if report.Total.Attacks < 100 || report.Total.Failures != 0 {
		t.Errorf("%d Attacks, %d Failures; want at least 100, all successful", report.Total.Attacks, report.Total.Failures)
	}
	if b.publications.Load() == 0 || b.subscriptions.Load() == 0 {
		t.Errorf("the broker got %d publications and %d subscriptions", b.publications.Load(), b.subscriptions.Load())
	}
	if n := b.accepted.Load(); n != users {
		t.Errorf("%d Virtual Users opened %d connections, want one each", users, n)
	}
	eventually(t, "every connection closed after the Run", func() bool { return b.open.Load() == 0 })
	if n := b.disconnects.Load(); n != users {
		t.Errorf("the broker got %d DISCONNECT for %d connections", n, users)
	}
}

// Connecting is not what the Attack measures.
func TestConnectingIsNotCountedInTheAttack(t *testing.T) {
	const connack = 300 * time.Millisecond
	b := newBroker(t, connack)
	report := run(t, closed(2, 10), connected(b.connector(t), "telemetry"))
	row := report.Attackers[0]
	if row.Failures != 0 {
		t.Fatalf("%d Failures of %d Attacks", row.Failures, row.Attacks)
	}
	if longest := row.ServiceTime.Max(); longest >= connack/2 {
		t.Errorf("the longest Attack took %v: it includes the %v the broker takes to accept a connection", longest, connack)
	}
}

// A connection attempt ends with the Attack: when the broker does not
// answer, the Attack fails at its timeout, and the attempt is given up.
func TestConnectingStopsAtTheAttackTimeout(t *testing.T) {
	b := newBroker(t, -1)
	plan := closed(2, 4)
	plan.SetAttackTimeout(50 * time.Millisecond)
	start := time.Now()
	report := run(t, plan, connected(b.connector(t), "telemetry"))
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("the Run took %v: connecting waited for paho's 30s timeout", elapsed)
	}
	row := report.Attackers[0]
	if row.Attacks < 4 || row.Failures != row.Attacks {
		t.Errorf("%d Attacks, %d Failures; want every Attack to fail", row.Attacks, row.Failures)
	}
	for _, f := range row.FailureCategories {
		if f.Name != ultron.CategoryTimeout {
			t.Errorf("Failure category %q, want %q", f.Name, ultron.CategoryTimeout)
		}
	}
	eventually(t, "every abandoned attempt closed", func() bool { return b.open.Load() == 0 })
}

// Outside of an Attack with a deadline, cancelling ctx still ends the wait.
func TestConnectingStopsWhenTheAttackIsCancelled(t *testing.T) {
	b := newBroker(t, -1)
	opts := b.options().SetConnectTimeout(time.Second)
	c, err := mqtt.NewConnector(opts)
	if err != nil {
		t.Fatal(err)
	}
	var took atomic.Int64
	slow := attackerFunc(func(ctx context.Context) error {
		ctx, cancel := context.WithCancel(ctx)
		time.AfterFunc(20*time.Millisecond, cancel)
		start := time.Now()
		err := connected(c, "telemetry").Fire(ctx)
		took.Store(int64(time.Since(start)))
		return err
	})
	report := run(t, closed(1, 1), slow)
	if report.Total.Failures == 0 {
		t.Error("the Attack succeeded without a connection")
	}
	if d := time.Duration(took.Load()); d > 500*time.Millisecond {
		t.Errorf("Fire returned %v after ctx was cancelled at 20ms", d)
	}
	eventually(t, "the abandoned attempt closed", func() bool { return b.open.Load() == 0 })
}

type attackerFunc func(context.Context) error

func (attackerFunc) Name() string                     { return "func" }
func (f attackerFunc) Fire(ctx context.Context) error { return f(ctx) }

// The Connector works on its own copy of the options, and names each
// connection after the caller's client ID.
func TestConnectorLeavesTheOptionsOfTheCallerAlone(t *testing.T) {
	b := newBroker(t, 0)
	opts := b.options().SetClientID("device").SetConnectRetry(true)
	c, err := mqtt.NewConnector(opts)
	if err != nil {
		t.Fatal(err)
	}
	run(t, closed(2, 4), connected(c, "telemetry"))
	if opts.ClientID != "device" || !opts.ConnectRetry {
		t.Errorf("the options of the caller changed: client ID %q, ConnectRetry %v", opts.ClientID, opts.ConnectRetry)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.clientIDs) != 2 || b.clientIDs[0] == b.clientIDs[1] {
		t.Fatalf("client IDs %q, want two different ones", b.clientIDs)
	}
	for _, id := range b.clientIDs {
		if len(id) <= len("device-") || id[:len("device-")] != "device-" {
			t.Errorf("client ID %q, want device-<worker>-<virtual user>", id)
		}
	}
}

func TestNewConnectorNeedsABroker(t *testing.T) {
	if _, err := mqtt.NewConnector(nil); err == nil {
		t.Error("NewConnector accepted no options")
	}
	if _, err := mqtt.NewConnector(paho.NewClientOptions()); err == nil {
		t.Error("NewConnector accepted options without a broker")
	}
}

// Outside a Run there is no Virtual User to keep the connection: the Attack
// fails rather than leaving a connection behind.
func TestAConnectorOnlyWorksInARun(t *testing.T) {
	b := newBroker(t, 0)
	if err := connected(b.connector(t), "telemetry").Fire(context.Background()); err == nil {
		t.Error("Fire succeeded outside a Run")
	}
	if n := b.accepted.Load(); n != 0 {
		t.Errorf("%d connections opened outside a Run", n)
	}
}
