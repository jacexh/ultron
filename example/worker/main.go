// Worker connects to a Controller (see ../controller) and runs its share of
// the load. By default it stays and keeps reconnecting; with -oneshot it
// exits once the Run is over.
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
	controller := flag.String("controller", "localhost:2021", "the address of the Controller")
	name := flag.String("name", "", "the display name of this Worker (default: host name and process ID)")
	target := flag.String("target", "http://localhost:8080", "the system under test")
	oneShot := flag.Bool("oneshot", false, "exit once the Run is over")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	opts := []ultron.WorkerOption{ultron.WithControllerAddress(*controller), ultron.WithWorkerName(*name)}
	if *oneShot {
		opts = append(opts, ultron.WithOneShot())
	}
	if err := ultron.RunWorker(ctx, loadtest.Mix(*target), opts...); err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
