package ultron_test

// A few Runs over real gRPC on an in-memory network (bufconn). They run in
// real time, with short report periods.

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	"github.com/jacexh/ultron/v3"
	pb "github.com/jacexh/ultron/v3/internal/ultronpb"
)

const bufAddress = "passthrough:///bufnet"

func bufDialer(lis *bufconn.Listener) grpc.DialOption {
	return grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) })
}

// bufWorker runs a Worker connected to lis until the test ends; its
// RunWorker error arrives on the returned channel.
func bufWorker(t *testing.T, lis *bufconn.Listener, mix *ultron.Mix, name string, opts ...ultron.WorkerOption) <-chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	var wg sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})
	opts = append([]ultron.WorkerOption{
		ultron.WithControllerAddress(bufAddress), ultron.WithWorkerName(name), ultron.WithDialOptions(bufDialer(lis)),
	}, opts...)
	wg.Go(func() { errc <- ultron.RunWorker(ctx, mix, opts...) })
	return errc
}

// rawWorker opens the stream of a hand-made Worker to lis.
func rawWorker(t *testing.T, lis *bufconn.Listener) (grpc.BidiStreamingClient[pb.WorkerMessage, pb.ControllerMessage], context.CancelFunc) {
	t.Helper()
	cc, err := grpc.NewClient(bufAddress, grpc.WithTransportCredentials(insecure.NewCredentials()), bufDialer(lis))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cc.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	stream, err := pb.NewControllerClient(cc).Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return stream, cancel
}

func journeyAttacker(name string) ultron.Attacker {
	return newAttacker(name, func(ctx context.Context) error {
		if err := ultron.Step(ctx, "login", func(context.Context) error {
			time.Sleep(10 * time.Millisecond)
			return nil
		}); err != nil {
			return err
		}
		ultron.Count(ctx, "bytes", 100)
		ultron.Observe(ctx, "size", 3)
		time.Sleep(10 * time.Millisecond)
		if n, _ := ultron.VirtualUserIndex(ctx); n == 0 {
			return errors.New("boom")
		}
		return nil
	})
}

func TestARunOverGRPCCarriesEveryKindOfStatistic(t *testing.T) {
	lis := bufconn.Listen(1 << 20)
	mix := mixOf(journeyAttacker("a"))
	bufWorker(t, lis, mix, "w0")
	bufWorker(t, lis, mix, "w1")

	report, err := ultron.Run(t.Context(), planOf(ultron.Stage{
		Load: ultron.ClosedModel{Concurrency: 4, Ramp: 200 * time.Millisecond},
		Exit: ultron.ExitAfter(time.Second),
	}), ultron.WithListener(lis), ultron.WithMix(mix), ultron.WithExpectedWorkers(2), ultron.WithReportInterval(100*time.Millisecond))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(report.Workers) != 2 {
		t.Fatalf("Report.Workers = %+v, want 2", report.Workers)
	}
	steady := report.Stages[0].Steady
	if steady == nil || !steady.Final || report.Stages[0].Ramp == nil || !report.Stages[0].Ramp.Final {
		t.Fatalf("segments = %+v, want both final", report.Stages[0])
	}
	row := segmentRow(t, steady, "a")
	// Virtual User 0 of each Worker fails: half the Attacks in Steady.
	if row.Attacks == 0 || row.Failures == 0 || row.Failures == row.Attacks {
		t.Errorf("Attacks, Failures = %d, %d; want some of both", row.Attacks, row.Failures)
	}
	if len(row.FailureCategories) != 1 || row.FailureCategories[0].Name != "boom" {
		t.Errorf("FailureCategories = %+v, want boom", row.FailureCategories)
	}
	if p50 := row.ServiceTime.Quantile(0.5); p50 < 20*time.Millisecond || p50 > 30*time.Millisecond {
		t.Errorf("p50 Service Time = %v, want about 20ms", p50)
	}
	if row.FailureServiceTime == nil || row.FailureServiceTime.Count() != row.Failures {
		t.Errorf("failed Service Time = %+v, want %d durations", row.FailureServiceTime, row.Failures)
	}
	if len(row.Steps) != 1 || row.Steps[0].Name != "login" || row.Steps[0].Count != row.Attacks {
		t.Errorf("Steps = %+v, want login once per Attack", row.Steps)
	}
	var count, observe bool
	for _, m := range row.Metrics {
		count = count || m.Name == "bytes" && m.Total == int64(100*row.Attacks)
		observe = observe || m.Name == "size" && m.Values != nil && m.Values.Count() == row.Attacks && m.Values.Max() == 3
	}
	if !count || !observe {
		t.Errorf("Metrics = %+v, want bytes counted and size observed once per Attack", row.Metrics)
	}
}

func TestAnOpenModelRunOverGRPCCarriesResponseTimesAndDropped(t *testing.T) {
	lis := bufconn.Listen(1 << 20)
	mix := mixOf(newAttacker("a", sleeping(30*time.Millisecond)))
	bufWorker(t, lis, mix, "w0")

	report, err := ultron.Run(t.Context(), planOf(ultron.Stage{
		Load: ultron.OpenModel{ArrivalRate: 100, MaxVirtualUsers: 1},
		Exit: ultron.ExitAfter(500 * time.Millisecond),
	}), ultron.WithListener(lis), ultron.WithReportInterval(100*time.Millisecond))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	steady := report.Stages[0].Steady
	row := segmentRow(t, steady, "a")
	if row.ResponseTime == nil || row.ResponseTime.Count() == 0 {
		t.Errorf("ResponseTime = %+v, want some", row.ResponseTime)
	}
	if steady.Dropped == nil || steady.Dropped.NoVirtualUser == 0 || steady.Dropped.Planned < 40 {
		t.Errorf("Dropped = %+v, want Attacks Dropped for want of a Virtual User out of about 50", steady.Dropped)
	}
}

func TestAWorkerOfAnotherMixIsRejectedOverGRPC(t *testing.T) {
	lis := bufconn.Listen(1 << 20)
	mix := mixOf(newAttacker("a", sleeping(10*time.Millisecond)))
	bufWorker(t, lis, mix, "good")
	errc := bufWorker(t, lis, mixOf(newAttacker("b", sleeping(10*time.Millisecond))), "bad")

	result := make(chan error, 1)
	go func() {
		_, err := ultron.Run(t.Context(), closedPlan(1, time.Second), ultron.WithListener(lis), ultron.WithMix(mix), ultron.WithReportInterval(100*time.Millisecond))
		result <- err
	}()
	var rejected *ultron.RejectedError
	if err := <-errc; !errors.As(err, &rejected) || !strings.Contains(rejected.Reason, "Mix") {
		t.Errorf("RunWorker = %v, want a RejectedError about the Mix", err)
	}
	if err := <-result; err != nil {
		t.Errorf("Run: %v", err)
	}
}

func TestARegistrationOfAnotherProtocolVersionIsRejectedOverGRPC(t *testing.T) {
	lis := bufconn.Listen(1 << 20)
	mix := mixOf(newAttacker("a", sleeping(10*time.Millisecond)))
	bufWorker(t, lis, mix, "good")
	go func() {
		_, _ = ultron.Run(t.Context(), closedPlan(1, 2*time.Second), ultron.WithListener(lis), ultron.WithReportInterval(100*time.Millisecond))
	}()

	stream, _ := rawWorker(t, lis)
	if err := stream.Send(&pb.WorkerMessage{Body: &pb.WorkerMessage_Register{Register: &pb.Registration{ProtocolVersion: 99, Name: "old"}}}); err != nil {
		t.Fatal(err)
	}
	m, err := stream.Recv()
	if err != nil {
		t.Fatalf("Recv: %v", err)
	}
	if r := m.GetReject(); r == nil || !strings.Contains(r.GetReason(), "protocol version 99") {
		t.Fatalf("answer = %v, want a rejection about protocol version 99", m)
	}
	if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
		t.Errorf("after the rejection Recv = %v, want the stream closed", err)
	}
}

func TestTheControllerNoticesABrokenStreamAndChecksReportSequenceNumbers(t *testing.T) {
	lis := bufconn.Listen(1 << 20)
	mix := mixOf(newAttacker("a", sleeping(10*time.Millisecond)))
	bufWorker(t, lis, mix, "real")
	type outcome struct {
		report *ultron.Report
		err    error
	}
	result := make(chan outcome, 1)
	go func() {
		r, err := ultron.Run(t.Context(), closedPlan(2, 2*time.Second), ultron.WithListener(lis), ultron.WithMix(mix),
			ultron.WithExpectedWorkers(2), ultron.WithReportInterval(100*time.Millisecond))
		result <- outcome{r, err}
	}()

	stream, cancel := rawWorker(t, lis)
	if err := stream.Send(&pb.WorkerMessage{Body: &pb.WorkerMessage_Register{Register: &pb.Registration{
		ProtocolVersion: 1, Name: "raw", Attackers: []*pb.AttackerWeight{{Name: "a", Weight: 1}},
		MixFingerprint: fingerprintOf(t, lis, mix),
	}}}); err != nil {
		t.Fatal(err)
	}
	var run uint64
	for run == 0 {
		m, err := stream.Recv()
		if err != nil {
			t.Fatalf("Recv: %v", err)
		}
		if m.GetReject() != nil {
			t.Fatalf("rejected: %v", m.GetReject().GetReason())
		}
		run = m.GetShare().GetRun()
	}
	for _, seq := range []uint64{1, 1, 3} {
		if err := stream.Send(&pb.WorkerMessage{Body: &pb.WorkerMessage_Stats{Stats: &pb.StatsReport{Run: run, Seq: seq}}}); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(200 * time.Millisecond)
	cancel() // the stream breaks
	broke := time.Now()

	o := <-result
	if o.err != nil {
		t.Fatalf("Run: %v", o.err)
	}
	var gaps int
	for _, e := range eventsOf(o.report, ultron.EventWarning) {
		if strings.Contains(e.Message, "reports 2 to 2 never arrived") {
			gaps++
		}
	}
	if gaps != 1 {
		t.Errorf("events = %+v, want one warning about report 2", o.report.Events)
	}
	left := eventsOf(o.report, ultron.EventWorkerLeft)
	if len(left) != 1 || left[0].Worker.Name != "raw" || left[0].Time.Sub(broke) > time.Second {
		t.Errorf("left events = %+v, want raw at once after %v", left, broke)
	}
}

// fingerprintOf learns the Mix fingerprint the Controller expects by
// registering with a wrong one: the rejection names it.
func fingerprintOf(t *testing.T, lis *bufconn.Listener, mix *ultron.Mix) string {
	t.Helper()
	stream, cancel := rawWorker(t, lis)
	defer cancel()
	if err := stream.Send(&pb.WorkerMessage{Body: &pb.WorkerMessage_Register{Register: &pb.Registration{ProtocolVersion: 1, MixFingerprint: "x"}}}); err != nil {
		t.Fatal(err)
	}
	m, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	reason := m.GetReject().GetReason()
	_, after, ok := strings.Cut(reason, "the Mix of the Run (fingerprint ")
	if !ok {
		t.Fatalf("rejection %q names no fingerprint", reason)
	}
	return strings.TrimSuffix(after, ")")
}

func TestAWorkerNoticesWhenItsControllerGoesAway(t *testing.T) {
	lis := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	welcomed := make(chan struct{}, 1)
	pb.RegisterControllerServer(server, &vanishingController{welcomed: welcomed})
	go func() { _ = server.Serve(lis) }()
	t.Cleanup(server.Stop)

	errc := bufWorker(t, lis, mixOf(newAttacker("a", sleeping(10*time.Millisecond))), "w0",
		ultron.WithOneShot(), ultron.WithConnectTimeout(300*time.Millisecond))
	<-welcomed
	start := time.Now()
	server.Stop() // the Controller is gone for good
	if err := <-errc; !errors.Is(err, ultron.ErrControllerUnreachable) {
		t.Fatalf("RunWorker = %v, want ErrControllerUnreachable", err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("the Worker took %v to give up, want well under the loss timeout of a minute", took)
	}
}

// vanishingController welcomes a Worker with a loss timeout of a minute and
// ends the stream at once.
type vanishingController struct {
	pb.UnimplementedControllerServer
	welcomed chan<- struct{}
}

func (c *vanishingController) Connect(stream grpc.BidiStreamingServer[pb.WorkerMessage, pb.ControllerMessage]) error {
	if _, err := stream.Recv(); err != nil {
		return err
	}
	err := stream.Send(&pb.ControllerMessage{Body: &pb.ControllerMessage_Welcome{Welcome: &pb.Welcome{
		ReportInterval: int64(time.Second), LossTimeout: int64(time.Minute), FinalizeTimeout: int64(time.Second),
		AbortTimeout: int64(time.Second), CleanupTimeout: int64(time.Second), StepLimit: 10, CategoryLimit: 10, MetricLimit: 10,
	}}})
	select {
	case c.welcomed <- struct{}{}:
	default:
	}
	<-stream.Context().Done()
	return err
}
