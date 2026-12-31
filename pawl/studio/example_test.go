package studio_test

import (
	"context"
	"errors"
	"log"
	"os"

	"github.com/imranbru99/mastra-alternative-source-code/pawl"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/studio"
)

func ExampleConnect() {
	ctx := context.Background()
	e := pawl.New(pawl.Memory(), pawl.Options{Name: "shop"})
	link, err := studio.Connect(e, studio.Options{
		URL: "https://studio.example.com",
		Key: os.Getenv("PAWL_KEY"),
		Allow: func(_ context.Context, r studio.Request) error {
			if r.Workflow == "payout" {
				return errors.New("payouts are started by the bookkeeping")
			}
			return nil
		},
	})
	if err != nil {
		log.Print(err)
		return
	}
	go func() {
		if err := link.Run(ctx); err != nil {
			log.Print(err)
		}
	}()
	if err := e.Work(ctx); err != nil {
		log.Print(err)
	}
}
