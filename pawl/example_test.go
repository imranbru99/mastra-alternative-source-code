package pawl_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/imranbru99/mastra-alternative-source-code/pawl"
)

// engineFor starts an engine for an example and returns a function that ends it.
func engineFor(w ...pawl.Definition) (*pawl.Engine, func()) {
	e := pawl.New(pawl.Memory(), pawl.Options{Poll: 5 * time.Millisecond})
	if err := e.Add(w...); err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = e.Work(ctx) }()
	return e, func() { cancel(); <-done }
}

func Example() {
	greet := pawl.Step("greet", func(_ *pawl.Ctx, name string) (string, error) {
		return "Hello " + name, nil
	})
	shout := pawl.Step("shout", func(_ *pawl.Ctx, s string) (string, error) {
		return s + "!", nil
	})
	hello := pawl.Define("hello", 1, "Greets somebody loudly", greet.Then(shout))

	e := pawl.New(pawl.Memory(), pawl.Options{Name: "greeter"})
	if err := e.Add(hello); err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = e.Work(ctx) }()

	id, err := hello.Start(ctx, e, "Ada")
	if err != nil {
		log.Fatal(err)
	}
	out, err := hello.Wait(ctx, e, id)
	fmt.Println(out, err)
	// Output: Hello Ada! <nil>
}

func ExampleEach() {
	resize := pawl.Step("resize", func(_ *pawl.Ctx, picture string) (string, error) {
		return "small-" + picture, nil
	})
	album := pawl.Define("album", 1, "", pawl.Each("pictures", 4, resize))
	e, stop := engineFor(album)
	defer stop()
	id, _ := album.Start(context.Background(), e, []string{"sea.jpg", "hill.jpg"})
	fmt.Println(album.Wait(context.Background(), e, id))
	// Output: [small-sea.jpg small-hill.jpg] <nil>
}

func ExampleAsk() {
	type Approval struct {
		Approve bool   `json:"approve"`
		Note    string `json:"note,omitempty"`
	}
	ask := pawl.Ask[int, Approval]("approve", func(euros int) pawl.Question {
		return pawl.Question{Title: fmt.Sprintf("Pay %d euros?", euros)}
	}, pawl.Within(48*time.Hour))
	pay := pawl.Step("pay", func(_ *pawl.Ctx, a Approval) (string, error) {
		if !a.Approve {
			return "", pawl.Permanentf("declined: %s", a.Note)
		}
		return "paid", nil
	})
	payment := pawl.Define("payment", 1, "", ask.Then(pay))
	e, stop := engineFor(payment)
	defer stop()
	ctx := context.Background()
	id, _ := payment.Start(ctx, e, 250)

	// The run waits now. In the studio, a person sees a form. A program can answer too:
	for {
		open, err := e.Pending(ctx, id)
		if err != nil {
			log.Fatal(err)
		}
		if len(open) > 0 {
			fmt.Println(open[0].Question.Title)
			_ = e.Answer(ctx, id, open[0].Path, Approval{Approve: true}, "Ada")
			break
		}
		time.Sleep(time.Millisecond)
	}
	fmt.Println(payment.Wait(ctx, e, id))
	// Output:
	// Pay 250 euros?
	// paid <nil>
}

func ExampleOnEvent() {
	type Delivered struct {
		By string `json:"by"`
	}
	wait := pawl.OnEvent[string, Delivered]("delivered", "parcel.delivered", func(parcel string) string { return parcel }, pawl.Within(72*time.Hour)).
		Otherwise(func(string) Delivered { return Delivered{By: "nobody"} })
	parcel := pawl.Define("parcel", 1, "", wait)
	e, stop := engineFor(parcel)
	defer stop()
	ctx := context.Background()
	id, _ := parcel.Start(ctx, e, "FK123")

	// Call this from your webhook, with the ID that the sender uses. A message that arrives twice counts once.
	for range 2 {
		fresh, err := e.Send(ctx, "msg-1", "parcel.delivered", "FK123", Delivered{By: "Noor"})
		fmt.Println(fresh, err)
	}
	fmt.Println(parcel.Wait(ctx, e, id))
	// Output:
	// true <nil>
	// false <nil>
	// {Noor} <nil>
}

func ExampleUndo() {
	book := pawl.Step("book", func(_ *pawl.Ctx, city string) (string, error) {
		return "room in " + city, nil
	}, pawl.Undo(func(_ *pawl.Ctx, _ string, room string) error {
		fmt.Println("cancelled:", room)
		return nil
	}))
	fly := pawl.Step("fly", func(_ *pawl.Ctx, _ string) (string, error) {
		return "", pawl.Permanentf("no seats left")
	})
	trip := pawl.Define("trip", 1, "", book.Then(fly))
	e, stop := engineFor(trip)
	defer stop()
	id, _ := trip.Start(context.Background(), e, "Oslo")
	_, err := trip.Wait(context.Background(), e, id)
	fmt.Println(errors.Is(err, pawl.ErrFailed))
	// Output:
	// cancelled: room in Oslo
	// true
}

func ExampleOnce() {
	tries := 0
	send := pawl.Step("send", func(_ *pawl.Ctx, to string) (string, error) {
		if tries++; tries == 1 {
			return "", errors.New("timeout") // the letter may have left the house
		}
		return "sent to " + to, nil
	}, pawl.Once())
	letter := pawl.Define("letter", 1, "", send)
	e, stop := engineFor(letter)
	defer stop()
	ctx := context.Background()
	id, _ := letter.Start(ctx, e, "Ada")
	for {
		open, _ := e.Pending(ctx, id)
		if len(open) > 0 {
			fmt.Println(open[0].Unknown)
			// Somebody has looked: the letter is not in the list of sent ones.
			_ = e.Resolve(ctx, id, open[0].Path, pawl.Again(), "Ada")
			break
		}
		time.Sleep(time.Millisecond)
	}
	fmt.Println(letter.Wait(ctx, e, id))
	// Output:
	// timeout
	// sent to Ada <nil>
}

func ExampleFlow_Out() {
	price := pawl.Step("price", func(_ *pawl.Ctx, item string) (int, error) { return len(item) * 10, nil })
	stock := pawl.Step("stock", func(_ *pawl.Ctx, cents int) (bool, error) { return cents > 0, nil })
	offer := pawl.Step("offer", func(c *pawl.Ctx, there bool) (string, error) {
		cents, err := price.Out(c) // the output of an earlier step
		return fmt.Sprintf("%d cents, in stock: %v", cents, there), err
	})
	w := pawl.Define("offer", 1, "", price.Then(stock).Then(offer))
	e, stop := engineFor(w)
	defer stop()
	id, _ := w.Start(context.Background(), e, "teapot")
	fmt.Println(w.Wait(context.Background(), e, id))
	// Output: 60 cents, in stock: true <nil>
}
