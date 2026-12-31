// Command refund asks a person before money goes back. Without PAWL_KEY the
// question is answered on the command line, with it in the studio.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/imranbru99/mastra-alternative-source-code/pawl"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/sqlite"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/studio"
)

type Refund struct {
	Order string `json:"order" doc:"The number of the order"`
	Cents int    `json:"cents" min:"1"`
	IBAN  string `json:"iban" pawl:"secret"` // never leaves this machine
}

type Decision struct {
	Yes  bool   `json:"yes" doc:"Pay the money back"`
	Note string `json:"note,omitempty"`
}

type State struct {
	Refund   Refund   `json:"refund"`
	Decision Decision `json:"decision"`
}

func pay(c *pawl.Ctx, s State) (string, error) {
	if !s.Decision.Yes {
		return "refused: " + s.Decision.Note, nil
	}
	// A real service gets c.Key() as its idempotency key. The key is the same in every try.
	return fmt.Sprintf("paid %d cents for order %s", s.Refund.Cents, s.Refund.Order), nil
}

func main() {
	ask := pawl.Ask[Refund, Decision]("decide", func(r Refund) pawl.Question {
		return pawl.Question{Title: fmt.Sprintf("Pay back %.2f euros for order %s?", float64(r.Cents)/100, r.Order)}
	}, pawl.Within(72*time.Hour)).Otherwise(func(Refund) Decision { return Decision{Note: "nobody has decided"} })

	keep := pawl.Step("read", func(_ *pawl.Ctx, r Refund) (Refund, error) { return r, nil })
	both := pawl.Both("ask", keep, ask, func(r Refund, d Decision) State { return State{r, d} })
	refund := pawl.Define("refund", 1, "Pays money back after a person has agreed",
		both.Then(pawl.Step("pay", pay, pawl.Tries(5, time.Second), pawl.Timeout(30*time.Second))))

	journal, err := sqlite.Open("refund.db")
	if err != nil {
		log.Fatal(err)
	}
	defer journal.Close()
	engine := pawl.New(journal, pawl.Options{Name: "refunds"})
	if err := engine.Add(refund); err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		if err := engine.Work(ctx); err != nil {
			log.Print(err)
		}
	}()

	id, err := refund.Start(ctx, engine, Refund{"1044", 2900, "NL00BANK0123456789"}, pawl.ID("refund-1044"))
	if err != nil {
		log.Fatal(err)
	}
	if key := os.Getenv("PAWL_KEY"); key != "" {
		link, err := studio.Connect(engine, studio.Options{URL: os.Getenv("PAWL_URL"), Key: key})
		if err != nil {
			log.Fatal(err)
		}
		go link.Run(ctx)
		fmt.Println("Answer in the studio, under Waiting for you.")
	} else {
		go answerHere(ctx, engine, id)
	}
	result, err := refund.Wait(ctx, engine, id)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(result)
	time.Sleep(time.Second) // the last records go to the studio
}

func answerHere(ctx context.Context, engine *pawl.Engine, id string) {
	for ; ctx.Err() == nil; time.Sleep(100 * time.Millisecond) {
		open, err := engine.Pending(ctx, id)
		if err != nil || len(open) == 0 {
			continue
		}
		var yes string
		fmt.Print(open[0].Question.Title, " (y/n) ")
		fmt.Scanln(&yes)
		if err := engine.Answer(ctx, id, open[0].Path, Decision{Yes: yes == "y"}, "me"); err != nil {
			log.Print(err)
		}
		return
	}
}
