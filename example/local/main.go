// Local runs the Plan in this process: a Controller and a Worker connected
// in-process. It prints the progress, writes the Report to report.json and
// exits with the code CI expects.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"

	"github.com/jacexh/ultron/example/v3/loadtest"
	"github.com/jacexh/ultron/v3"
)

func main() {
	target := flag.String("target", "http://localhost:8080", "the system under test")
	flag.Parse()

	// Ctrl-C aborts the Run.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	report, err := ultron.Run(ctx, loadtest.Plan(),
		ultron.WithMix(loadtest.Mix(*target)),
		ultron.WithOutput(ultron.NewConsoleOutput(os.Stdout)),
		ultron.WithOutput(ultron.NewJSONFileOutput("report.json")),
	)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(ultron.ExitCode(report, err))
}
