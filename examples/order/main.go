// Command order can be killed at any moment. Start it, kill it, and start it
// again: it goes on after the last finished step.
package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/imranbru99/mastra-alternative-source-code/pawl"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/sqlite"
)

// slow makes a step that takes two seconds, so that there is time to press Ctrl+C.
func slow(name string) pawl.Flow[string, string] {
	return pawl.Step(name, func(c *pawl.Ctx, order string) (string, error) {
		fmt.Printf("%s, try %d ...", name, c.Try())
		select {
		case <-time.After(2 * time.Second):
		case <-c.Done():
			return "", c.Err()
		}
		fmt.Println(" done")
		return order, nil
	})
}

func main() {
	order := pawl.Define("order", 1, "Four slow steps", slow("check").Then(slow("reserve")).Then(slow("charge")).Then(slow("ship")))

	journal, err := sqlite.Open("order.db")
	if err != nil {
		log.Fatal(err)
	}
	defer journal.Close()
	engine := pawl.New(journal, pawl.Options{Name: "order"})
	if err := engine.Add(order); err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		if err := engine.Work(ctx); err != nil {
			log.Print(err)
		}
	}()

	// The ID is chosen here, so a second start of the program finds the run of the first one.
	id, err := order.Start(ctx, engine, "tea", pawl.ID("order-1"))
	if err != nil {
		log.Fatal(err)
	}
	what, err := order.Wait(ctx, engine, id)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("shipped:", what)
}
