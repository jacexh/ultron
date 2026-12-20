// Controller runs the Plan once over the Workers that connect to it (see
// ../worker), then exits with the code CI expects. It waits for the
// expected number of Workers, at most a minute.
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"

	"github.com/jacexh/ultron/example/v3/scenario"
	"github.com/jacexh/ultron/v3"
)

func main() {
	addr := flag.String("listen", ":2021", "the address Workers connect to")
	workers := flag.Int("workers", 2, "how many Workers to wait for")
	flag.Parse()

	lis, err := net.Listen("tcp", *addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	// The Controller's Mix is the reference: Workers with another Mix are
	// rejected. The target address only matters on the Workers.
	report, err := ultron.Run(ctx, scenario.Plan(),
		ultron.WithListener(lis),
		ultron.WithMix(scenario.Mix("")),
		ultron.WithExpectedWorkers(*workers),
		ultron.WithMinWorkers(1),
		ultron.WithOutput(ultron.NewConsoleOutput(os.Stdout)),
		ultron.WithOutput(ultron.NewJSONFileOutput("report.json")),
	)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(ultron.ExitCode(report, err))
}
