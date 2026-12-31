package shop

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"
)

// ChildArg makes the server program play the shop instead. The demo of the
// studio starts itself with it, so that the shop is a program of its own, with a
// journal of its own, that can crash.
const ChildArg = "example-shop"

// Child plays the shop if the program was started for that, and reports whether it was.
// The first line of the standard input has the options. When the input ends, the shop closes.
func Child() bool {
	if len(os.Args) != 2 || os.Args[1] != ChildArg {
		return false
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	in := bufio.NewReader(os.Stdin)
	line, err := in.ReadBytes('\n')
	var o Options
	if err != nil || json.Unmarshal(line, &o) != nil {
		log.Fatal("the shop has got no options")
	}
	go func() { _, _ = io.Copy(io.Discard, in); stop() }()
	o.Say = func(s string) { fmt.Println(s) }
	if err := Run(ctx, o); err != nil {
		log.Fatal(err)
	}
	return true
}
