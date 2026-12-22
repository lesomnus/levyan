// Command levyan-admin is the operator's entry point and its tool:
// `levyan-admin serve` beside a deployment, on a listener only the operators'
// network reaches, and every other command asking it from wherever the
// operator is. `levyan`, the binary products reach, links none of it.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	admincli "github.com/lesomnus/levyan/cli/admin"
	"github.com/lesomnus/levyan/cmd"
)

func main() {
	// Both of the signals a process is asked to stop with. Ctrl-C is the first;
	// `docker stop` and every orchestrator send the second, and Go ends a
	// process that does not take it on the spot, with status 143: nothing in
	// `levyan-admin serve` about stopping is run where levyan is deployed.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var c cmd.Config
	if err := admincli.Cmd(&c).Run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "levyan-admin:", err)
		os.Exit(1)
	}
}
