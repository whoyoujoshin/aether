// Command e2e runs Aether's local full-stack end-to-end harness.
//
//	go run ./e2e/cmd/e2e
//	go run ./e2e/cmd/e2e --scenario 1,2
//	E2E_KEEP=1 go run ./e2e/cmd/e2e --scenario 4
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/whoyoujoshin/aether/e2e"
)

func main() {
	scenario := flag.String("scenario", "", "comma-separated scenarios to run (1-5); empty runs all")
	keep := flag.Bool("keep", false, "keep the temp work directory")
	flag.Parse()

	want := e2e.Scenarios
	if *scenario != "" {
		want = nil
		for _, p := range strings.Split(*scenario, ",") {
			p = strings.TrimSpace(p)
			if p != "" {
				want = append(want, p)
			}
		}
	}

	needStack := false
	for _, s := range want {
		if s != "5" {
			needStack = true
			break
		}
	}

	var stack *e2e.Stack
	if needStack {
		s, err := e2e.Start(e2e.Options{KeepWork: *keep || os.Getenv("E2E_KEEP") == "1"})
		if err != nil {
			fmt.Fprintf(os.Stderr, "start: %v\n", err)
			os.Exit(1)
		}
		stack = s
		defer stack.Stop()
		fmt.Printf("stack up: rpc %s grpc %s work %s\n", stack.RPC(), stack.GRPC(), stack.Work)
	}

	failed := false
	for _, name := range want {
		fmt.Printf("== scenario %s\n", name)
		if err := e2e.RunScenario(stack, name); err != nil {
			fmt.Fprintf(os.Stderr, "FAIL scenario %s: %v\n", name, err)
			failed = true
			break
		}
		fmt.Printf("PASS scenario %s\n", name)
	}
	if failed {
		os.Exit(1)
	}
	fmt.Println("PASS: all selected scenarios")
}
