// Package shop is the example that the demo of the studio is connected with: an
// invented mail-order shop for seeds and tea. Its warehouse, payment service,
// suppliers and mail are imitations that only wait and answer. Everything that
// pawl does with them is real.
package shop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/imranbru99/mastra-alternative-source-code/pawl"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/agent"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/model"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/sqlite"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/studio"
)

// Order is what a customer has bought.
type Order struct {
	Number   string   `json:"number" doc:"The order number, such as 1050"`
	Customer string   `json:"customer" doc:"Name on the parcel"`
	Country  string   `json:"country" enum:"DE,DK,NL,SE,IS"`
	Items    []string `json:"items" doc:"One per line, such as 3 x tomato"`
	Card     string   `json:"card" pawl:"secret" doc:"The token from the payment form. The example takes any text"`
	Note     string   `json:"note,omitempty"`
}

// Checked is an order whose items and prices are known.
type Checked struct {
	Order   Order    `json:"order"`
	Lines   []Line   `json:"lines"`
	Cents   int64    `json:"cents"`
	Parcels []Parcel `json:"parcels"`
}

// Line is one kind of goods.
type Line struct {
	Item   string `json:"item"`
	Number int    `json:"number"`
	Cents  int64  `json:"cents"`
}

// Parcel is what goes into one box.
type Parcel struct {
	Order string   `json:"order"`
	Items []string `json:"items"`
}

// Label is stuck on a parcel.
type Label struct {
	Order    string `json:"order"`
	Tracking string `json:"tracking"`
}

// Payment is what the payment service has confirmed.
type Payment struct {
	Reference string `json:"reference"`
	Cents     int64  `json:"cents"`
}

// Approval is the answer to the question about a large order.
type Approval struct {
	Approve bool   `json:"approve" doc:"Send it"`
	Note    string `json:"note,omitempty" doc:"For the colleagues who pack"`
}

// Pickup is the message of the carrier.
type Pickup struct {
	Driver string `json:"driver"`
}

var prices = map[string]int64{"tomato": 320, "basil": 280, "poppy": 250, "lavender": 390, "green tea": 1450, "mint tea": 990, "teapot": 6900, "greenhouse": 48900}

func short(c *pawl.Ctx, ms int) error {
	t := time.NewTimer(time.Duration(ms) * time.Millisecond)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-c.Done():
		return c.Err()
	}
}

func check(c *pawl.Ctx, o Order) (Checked, error) {
	out := Checked{Order: o}
	box := []string{}
	for _, l := range o.Items {
		n, name, ok := strings.Cut(l, " x ")
		num, err := strconv.Atoi(strings.TrimSpace(n))
		name = strings.TrimSpace(name)
		if !ok || err != nil || num < 1 || num > 500 {
			return out, pawl.Permanentf("%q is not a line of an order, write 3 x tomato", l)
		}
		p, ok := prices[name]
		if !ok {
			return out, pawl.Permanentf("the shop does not sell %q", name)
		}
		out.Lines = append(out.Lines, Line{name, num, p * int64(num)})
		out.Cents += p * int64(num)
		if box = append(box, l); len(box) == 2 {
			out.Parcels, box = append(out.Parcels, Parcel{o.Number, box}), nil
		}
	}
	if len(out.Lines) == 0 {
		return out, pawl.Permanentf("the order is empty")
	}
	if len(box) > 0 {
		out.Parcels = append(out.Parcels, Parcel{o.Number, box})
	}
	return out, short(c, 120)
}

func euros(cents int64) string { return fmt.Sprintf("%d.%02d euros", cents/100, cents%100) }

// orders builds the workflow of an order. atPack is called when a parcel is being packed.
func orders(atPack func(order string)) pawl.Workflow[Order, string] {
	checked := pawl.Step("check", check, pawl.About("Reads the lines, looks up the prices and plans the parcels"))
	reserve := pawl.Step("reserve", func(c *pawl.Ctx, o Checked) (Checked, error) {
		return o, short(c, 260)
	}, pawl.About("Puts the goods aside in the warehouse"), pawl.Undo(func(c *pawl.Ctx, o Checked, _ Checked) error {
		c.Note("Put %d kinds of goods back on the shelf", len(o.Lines))
		return short(c, 150)
	}))
	approve := pawl.Ask[Checked, Approval]("approve", func(o Checked) pawl.Question {
		return pawl.Question{Title: "Send order " + o.Order.Number + " for " + euros(o.Cents) + "?", Text: o.Order.Customer + " in " + o.Order.Country + " has ordered:\n" + strings.Join(o.Order.Items, "\n"), Manager: true}
	}, pawl.Within(5*24*time.Hour), pawl.About("Orders over 300 euros are looked at by a manager"))
	size := pawl.Branch("size", func(o Checked) string {
		if o.Cents > 30000 {
			return "over 300 euros"
		}
		return "usual"
	}, pawl.When("over 300 euros", approve.Then(pawl.Step("approved", func(c *pawl.Ctx, a Approval) (Checked, error) {
		if !a.Approve {
			return Checked{}, pawl.Permanentf("the order was declined. %s", a.Note)
		}
		return checked.Out(c)
	}))), pawl.When("usual", pawl.Step("fine", func(_ *pawl.Ctx, o Checked) (Checked, error) { return o, nil })))
	charge := pawl.Step("charge", func(c *pawl.Ctx, o Checked) (Payment, error) {
		if err := short(c, 420); err != nil {
			return Payment{}, err
		}
		if o.Order.Card == "breaks-off" {
			return Payment{}, errors.New("the connection to the payment service broke off before it answered")
		}
		return Payment{"pay-" + o.Order.Number, o.Cents}, nil
	}, pawl.Once(), pawl.About("Takes the money. Never twice: if the outcome is not known, a person is asked"), pawl.Undo(func(c *pawl.Ctx, _ Checked, p Payment) error {
		c.Note("Paid back %s", euros(p.Cents))
		return short(c, 300)
	}))
	split := pawl.Step("split", func(c *pawl.Ctx, _ Payment) ([]Parcel, error) {
		o, err := checked.Out(c)
		return o.Parcels, err
	}, pawl.About("One element for each parcel"))
	pack := pawl.Step("pack", func(c *pawl.Ctx, p Parcel) (Parcel, error) {
		atPack(p.Order)
		return p, short(c, 700)
	}, pawl.About("Somebody puts the goods into the box"))
	label := pawl.Step("label", func(c *pawl.Ctx, p Parcel) (Label, error) {
		o, err := checked.Out(c)
		if err != nil {
			return Label{}, err
		}
		if err := short(c, 200); err != nil {
			return Label{}, err
		}
		if o.Order.Country == "IS" {
			return Label{}, pawl.Permanentf("the carrier has no tariff for IS")
		}
		if c.Try() == 1 && len(p.Items) == 1 && strings.Contains(p.Items[0], "teapot") {
			return Label{}, errors.New("the carrier answered 503, service unavailable")
		}
		return Label{p.Order, "FK" + strings.ToUpper(c.Key()[:8])}, nil
	}, pawl.Tries(4, 1500*time.Millisecond), pawl.About("Buys a label from the carrier"))
	ready := pawl.Step("ready", func(c *pawl.Ctx, l []Label) (Order, error) {
		c.Note("%d parcels stand at the door", len(l))
		return pawl.Input[Order](c)
	})
	picked := pawl.OnEvent[Order, Pickup]("picked-up", "carrier.picked-up", func(o Order) string { return o.Number }, pawl.Within(72*time.Hour), pawl.About("The carrier tells us when the parcels are on the way")).
		Otherwise(func(Order) Pickup { return Pickup{"unknown"} })
	tell := pawl.Step("tell", func(c *pawl.Ctx, p Pickup) (string, error) {
		o, err := pawl.Input[Order](c)
		if err != nil {
			return "", err
		}
		return "Told " + o.Customer + " that the parcels are on the way with " + p.Driver, short(c, 180)
	}, pawl.About("Writes to the customer"))
	return pawl.Define("order", 3, "From the order in the shop to the parcel at the door of the customer",
		checked.Then(reserve).Then(size).Then(charge).Then(split).Then(pawl.Each("parcels", 2, pack.Then(label))).Then(ready).Then(picked).Then(tell))
}

// Letter is a letter of a customer.
type Letter struct {
	From  string `json:"from"`
	Text  string `json:"text" doc:"What the customer has written"`
	Draft string `json:"draft,omitempty" doc:"Leave empty"`
	Wish  string `json:"wish,omitempty" doc:"Leave empty"`
	Good  bool   `json:"good,omitempty" doc:"Leave empty"`
}

// Verdict is what a person says about a draft.
type Verdict struct {
	Good bool   `json:"good" doc:"The answer can be sent"`
	Wish string `json:"wish,omitempty" doc:"What is to be changed otherwise"`
}

type findOrder struct {
	Number string `json:"number" doc:"The number of the order"`
}

func letters() pawl.Workflow[Letter, string] {
	find := agent.NewTool("find_order", "Looks up an order", func(c *pawl.Ctx, f findOrder) (map[string]string, error) {
		if err := short(c, 160); err != nil {
			return nil, err
		}
		if f.Number != "1038" && f.Number != "1041" {
			return nil, errors.New("there is no order " + f.Number)
		}
		return map[string]string{"order": f.Number, "sent": "last Tuesday", "carrier": "delayed by snow, arrives within two days"}, nil
	})
	clerk := agent.Agent{Model: standIn{}, Task: "You answer letters to a shop for seeds and tea. Look up the order before you say anything about it. Be short and kind.", Tools: []agent.Tool{find}, Rounds: 5, MaxMicros: 50_000}
	draft := pawl.Step("draft", func(c *pawl.Ctx, l Letter) (Letter, error) {
		q := l.Text
		if l.Wish != "" {
			q += "\n\nYour last draft:\n" + l.Draft + "\n\nChange this: " + l.Wish
		}
		r, err := clerk.Run(c, "clerk", l.From, q)
		l.Draft = r.Text
		return l, err
	}, pawl.About("The model looks up the order and writes an answer"))
	read := pawl.Ask[Letter, Verdict]("read-over", func(l Letter) pawl.Question {
		return pawl.Question{Title: "Can this answer go to " + l.From + "?", Text: "The letter:\n" + l.Text + "\n\nThe answer:\n" + l.Draft}
	}, pawl.About("Nothing leaves the house unread"))
	take := pawl.Step("take-over", func(c *pawl.Ctx, v Verdict) (Letter, error) {
		l, err := draft.Out(c)
		l.Good, l.Wish = v.Good, v.Wish
		return l, err
	})
	send := pawl.Step("send", func(c *pawl.Ctx, l Letter) (string, error) {
		return "Sent to " + l.From, short(c, 200)
	}, pawl.Once(), pawl.About("Hands the letter to the mail server, once"))
	return pawl.Define("letter", 1, "Answers letters of customers. A model writes, a person reads, and only then it is sent",
		pawl.Loop("until-good", 4, draft.Then(read).Then(take), func(l Letter) bool { return !l.Good }).Then(send))
}

// standIn plays a language model by simple rules, so that the example needs no service. The prices are invented.
type standIn struct{}

func (standIn) Ask(ctx context.Context, r model.Request) (model.Answer, error) {
	select {
	case <-time.After(600 * time.Millisecond):
	case <-ctx.Done():
		return model.Answer{}, ctx.Err()
	}
	in, last := 0, r.Messages[len(r.Messages)-1]
	question := ""
	for _, m := range r.Messages {
		in += len(strings.Fields(m.Text)) + 4
		if m.Role == "user" {
			question = m.Text
		}
	}
	a := model.Answer{Message: model.Message{Role: "assistant"}}
	out := 60
	if last.Role == "tool" {
		switch {
		case strings.Contains(last.Text, "delayed"):
			a.Message.Text = "Thank you for asking. Your parcel left us last Tuesday. The carrier is late because of the snow and expects to be with you within two days."
			if strings.Contains(question, "Change this:") {
				a.Message.Text += " If anything has suffered from the cold, write to us and we send it again."
			}
		default:
			a.Message.Text = "Thank you for your letter. I could not find an order with this number. Would you look at your confirmation once more and send me the number on it?"
		}
	} else {
		num := "0"
		for _, w := range strings.FieldsFunc(question, func(r rune) bool { return r < '0' || r > '9' }) {
			if len(w) == 4 {
				num = w
				break
			}
		}
		b, _ := json.Marshal(findOrder{num})
		a.Message.Calls, out = []model.Call{{ID: "call_" + num, Tool: "find_order", Args: string(b)}}, 18
	}
	a.Used = pawl.Usage{Model: "stand-in", In: int64(in), Out: int64(out), Micros: int64(in*8 + out*32), Requests: 1}
	return a, nil
}

// Season says which catalogue is made.
type Season struct {
	Season string `json:"season" enum:"spring,summer,autumn,winter"`
	Year   int    `json:"year" min:"2026" max:"2040"`
}

func catalogue() pawl.Workflow[Season, string] {
	list := func(name string, n, ms int) pawl.Flow[Season, int] {
		return pawl.Step(name, func(c *pawl.Ctx, _ Season) (int, error) {
			if err := short(c, ms); err != nil {
				return 0, err
			}
			if name == "oldfield" && c.Try() < 3 {
				return 0, errors.New("the price list of Oldfield did not arrive completely")
			}
			return n, nil
		}, pawl.Tries(5, 700*time.Millisecond), pawl.About("Fetches the price list of this supplier"))
	}
	return pawl.Define("catalogue", 2, "Collects the price lists of the suppliers and makes the catalogue of a season",
		pawl.All("suppliers", list("green-valley", 212, 500), list("oldfield", 148, 350), list("marsh-and-co", 95, 900)).
			Then(pawl.Step("merge", func(c *pawl.Ctx, n []int) (int, error) {
				sum := 0
				for _, x := range n {
					sum += x
				}
				c.Note("%d kinds in three lists", sum)
				return sum, short(c, 400)
			}, pawl.About("Puts the lists together and throws out what is there twice"))).
			Then(pawl.Step("print", func(c *pawl.Ctx, n int) (string, error) {
				s, err := pawl.Input[Season](c)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("The catalogue for %s %d has %d kinds", s.Season, s.Year, n), short(c, 500)
			})))
}

// Care is a reminder for a customer.
type Care struct {
	Customer string `json:"customer"`
	Plant    string `json:"plant" enum:"tomato,basil,poppy,lavender"`
	Days     int    `json:"days" min:"0" max:"60" doc:"How many days after the delivery"`
}

func care() pawl.Workflow[Care, string] {
	return pawl.Define("care-letter", 1, "Sends a tip about a plant some days after the delivery",
		pawl.Until("days-later", func(c Care) time.Time { return time.Now().Add(time.Duration(c.Days) * 24 * time.Hour) }, pawl.About("Waits, also when the program is off")).
			Then(pawl.Step("tip", func(c *pawl.Ctx, x Care) (string, error) {
				return "Wrote to " + x.Customer + " about " + x.Plant, short(c, 200)
			}, pawl.About("Writes the letter"))))
}

// Options say where the example works.
type Options struct {
	Dir string       `json:"dir"` // for the journal
	URL string       `json:"url"` // of the studio, empty for none
	Key string       `json:"key"`
	Say func(string) `json:"-"` // gets "pack <order>" while a parcel is packed
}

// Run works until ctx ends.
func Run(ctx context.Context, o Options) error {
	if o.Say == nil {
		o.Say = func(string) {}
	}
	if err := os.MkdirAll(o.Dir, 0o700); err != nil {
		return err
	}
	j, err := sqlite.Open(filepath.Join(o.Dir, "shop.db"))
	if err != nil {
		return err
	}
	defer j.Close()
	e := pawl.New(j, pawl.Options{Name: "shop", Poll: 100 * time.Millisecond})
	orders, letters, catalogue, care := orders(func(n string) { o.Say("pack " + n) }), letters(), catalogue(), care()
	if err := e.Add(orders, letters, catalogue, care); err != nil {
		return err
	}
	if o.URL != "" {
		l, err := studio.Connect(e, studio.Options{URL: o.URL, Key: o.Key, Host: "example", Retry: 5 * time.Second, Allow: allow})
		if err != nil {
			return err
		}
		go func() {
			if err := l.Run(ctx); err != nil {
				slog.Error("the link with the studio has ended", "err", err)
			}
		}()
	}
	go func() {
		// the same IDs each time: a second start of the program does not order anything twice
		for i, x := range []Order{
			{"1040", "Marta Lind", "DK", []string{"4 x tomato", "2 x basil"}, "tok-a", ""},
			{"1041", "Jonas Pfeil", "DE", []string{"1 x teapot"}, "tok-b", "A present, please no invoice in the box"},
			{"1042", "Sigrún Jónsdóttir", "IS", []string{"2 x lavender", "1 x mint tea"}, "tok-c", ""},
			{"1043", "Allotment club Westerpark", "NL", []string{"1 x greenhouse", "40 x tomato"}, "tok-d", "For the spring fair"},
			{"1044", "Ewa Brandt", "SE", []string{"3 x poppy", "1 x green tea", "2 x mint tea"}, "tok-e", ""},
			{"1045", "Tom Visser", "NL", []string{"2 x green tea"}, "breaks-off", ""},
			{"1046", "Marta Lind", "DK", []string{"4 x tomato", "1 x basil"}, "tok-a", "The same as last time"},
		} {
			_, _ = orders.Start(ctx, e, x, pawl.ID("order-"+x.Number), pawl.By("web shop"))
			switch i {
			case 1:
				_, _ = catalogue.Start(ctx, e, Season{"spring", 2027}, pawl.ID("catalogue-spring-2027"), pawl.By("timer"))
				_, _ = letters.Start(ctx, e, Letter{From: "Ines Okafor", Text: "My order 1038 has not come yet. When will it be here?"}, pawl.ID("letter-311"), pawl.By("mailbox"))
			case 3:
				_, _ = letters.Start(ctx, e, Letter{From: "Pieter Smit", Text: "Where is order 9921? I have been waiting for a week."}, pawl.ID("letter-312"), pawl.By("mailbox"))
				_, _ = care.Start(ctx, e, Care{"Marta Lind", "tomato", 14}, pawl.ID("care-1040"), pawl.By("order-1040"))
				_, _ = care.Start(ctx, e, Care{"Jonas Pfeil", "basil", 0}, pawl.ID("care-1041"), pawl.By("order-1041"))
			}
			select {
			case <-time.After(700 * time.Millisecond):
			case <-ctx.Done():
				return
			}
		}
	}()
	go carrier(ctx, e)
	return e.Work(ctx)
}

func allow(_ context.Context, r studio.Request) error {
	if r.Kind == "start" && r.Workflow == "order" {
		var o Order
		if json.Unmarshal(r.Data, &o) == nil && o.Number < "1050" {
			return errors.New("numbers below 1050 belong to orders of the web shop")
		}
	}
	return nil
}

// carrier plays the company that picks up the parcels and sends a message.
func carrier(ctx context.Context, e *pawl.Engine) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
		runs, err := e.List(ctx, pawl.Filter{Workflow: "order", Status: pawl.Open})
		if err != nil {
			continue
		}
		for _, r := range runs {
			n := strings.TrimPrefix(r.ID, "order-")
			if n == "1046" { // this one is left waiting, to be seen in the studio
				continue
			}
			recs, err := e.Records(ctx, r.ID)
			if err != nil || len(recs) == 0 {
				continue
			}
			if last := recs[len(recs)-1]; last.Kind == pawl.WaitStarted && last.Wait != nil && last.Wait.For == "event" {
				_, _ = e.Send(ctx, "pickup-"+r.ID, last.Wait.Event, last.Wait.Key, Pickup{"Noor"})
			}
		}
	}
}
