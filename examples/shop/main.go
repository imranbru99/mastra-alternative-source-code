// Command shop is the example of the demo as a program of its own. Give it the
// address and the key of a studio, and watch its runs there:
//
//	PAWL_URL=http://127.0.0.1:8080 PAWL_KEY=pawl_... go run ./examples/shop
package main

import (
	"context"
	"log"
	"os"
	"os/signal"

	"github.com/imranbru99/mastra-alternative-source-code/internal/shop"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	log.Print("the shop is open, press Ctrl+C to close it")
	err := shop.Run(ctx, shop.Options{Dir: "shop-data", URL: os.Getenv("PAWL_URL"), Key: os.Getenv("PAWL_KEY"), Say: func(s string) { log.Print(s) }})
	if err != nil {
		log.Fatal(err)
	}
}
