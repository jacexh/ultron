// Resident keeps a Controller up: Runs are submitted, followed and stopped
// over its HTTP interface (the Web interface at /, the REST interface under
// /api/v1/, metrics at /metrics), one at a time, until Ctrl-C. With -listen
// it waits for Workers (see ../worker) instead of running its own.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"

	"github.com/jacexh/ultron/example/v3/scenario"
	"github.com/jacexh/ultron/v3"
)

func main() {
	httpAddr := flag.String("http", ":2017", "the address of the HTTP interface")
	listen := flag.String("listen", "", "the address Workers connect to; empty runs a Worker in this process")
	target := flag.String("target", "http://localhost:8080", "the system under test, for the Worker in this process")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	opts := []ultron.Option{ultron.WithMix(scenario.Mix(*target))}
	if *listen != "" {
		lis, err := net.Listen("tcp", *listen)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		opts = append(opts, ultron.WithListener(lis))
	}
	// The Plan is the default of the submission form.
	ctl, err := ultron.NewController(scenario.Plan(), opts...)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	srv := &http.Server{Addr: *httpAddr, Handler: ctl}
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, err)
			stop()
		}
	}()
	fmt.Printf("ultron: HTTP interface on %s\n", *httpAddr)
	_ = ctl.Serve(ctx) // until Ctrl-C
	_ = srv.Shutdown(context.Background())
}
