<p align="center"><img src="web/static/icon.svg" width="72" alt="Pawl logo"></p>
<h1 align="center">Pawl: Mastra alternative in Go</h1>
<p align="center">A Go library for workflows and agents that survive a crash, and a self-hosted studio that shows what happened.<br>Full source code: library, public site, user panel, team roles, billing, support desk and admin.</p>

![A run that was killed while it packed two parcels and went on after the restart](docs/screenshots/run.jpg)

## What it does

Mastra became known as a framework for writing agents and workflows in code, with a studio to try and watch them. Pawl is a counterpart for Go with one thing in the centre: work that takes minutes or weeks and must not begin again when the program is restarted. A pawl is the catch that keeps a ratchet wheel from turning back.

**The library**, imported by your own program:

- **A finished step stays finished.** Its result is in a journal on disk before the next step begins
- **Workflows with types**: steps in a row, at the same time, for each item, one of several ways, loops. The compiler checks that they fit together
- **Waiting costs nothing**: for a time, for a message, for the answer of a person. The program may be off in the meantime
- **Retries, time limits and undo** per step. When a run fails, what it did is undone, the last step first
- **Unknown outcomes are not guessed**: a payment that was on its way during the crash waits for somebody who looks
- **Agents with tools** as part of a step. A model answer that was received is never paid for twice
- **Secrets stay at home**: a field marked as secret does not leave the machine
- **Three journals**: in memory, one plain file, or SQLite for several processes on one machine

**The studio**, a web application for your team:

- **Every run as a drawing and on a time line**, with the input, output, tries, pauses, waits and the moment in which the program died
- **Questions with a form** made from the Go type, for editors or only for managers
- **Start, stop and repeat** from any step, if the program offers it. Finished steps are taken over
- **Two runs side by side**, with the first difference
- **Search in everything**, exports as CSV and JSON, live updates
- **Alarms** for failed, slow, stuck, expensive and unanswered runs, and **runbooks** that appear next to the error they belong to
- **Your program calls the studio**, never the other way round. When the studio is away, the work goes on and is delivered later, in order and once

Workflows, journal, studio and written stand-ins for models work without any language model.

## Screenshots

| A payment with an unknown outcome | A failed run, undone, with its runbook |
| --- | --- |
| ![Three ways to settle a step that was cut off](docs/screenshots/unknown.jpg) | ![The failed step, the undone steps and the runbook](docs/screenshots/failed.jpg) |

| Overview | A workflow and its start form |
| --- | --- |
| ![Latest runs, open questions and alarms](docs/screenshots/overview.jpg) | ![The drawing of a workflow, numbers and a form](docs/screenshots/workflow.jpg) |

| Questions for people | An agent that writes and a person who reads |
| --- | --- |
| ![Open questions with their forms](docs/screenshots/waiting.jpg) | ![A letter written with tools, waiting for approval](docs/screenshots/letter.jpg) |

| Two runs compared | Search |
| --- | --- |
| ![Differences between two runs](docs/screenshots/compare.jpg) | ![Runs that contain a word](docs/screenshots/search.jpg) |

| Alarms | Connected programs |
| --- | --- |
| ![Alarms with their rules](docs/screenshots/alarms.jpg) | ![A program and what it offers](docs/screenshots/programs.jpg) |

| Billing | Administration |
| --- | --- |
| ![Plans and invoices](docs/screenshots/billing.jpg) | ![Administration](docs/screenshots/admin.jpg) |

| Public site | On a phone |
| --- | --- |
| ![Home page](docs/screenshots/home.jpg) | <img src="docs/screenshots/phone.jpg" width="240" alt="A run on a phone"> |

The runs in the demo are real. `-demo` starts an invented seed and tea shop as a second process, and that process is killed once in the middle of its work. The shop, its customers and the texts of its model are made up.

## Use the library

You need Go 1.27 or newer. In your own module:

```bash
go get github.com/imranbru99/mastra-alternative-source-code/pawl
```

The import path is `github.com/imranbru99/mastra-alternative-source-code/pawl`. Your program does not load the web application.

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/imranbru99/mastra-alternative-source-code/pawl"
)

func main() {
	greet := pawl.Step("greet", func(_ *pawl.Ctx, name string) (string, error) {
		return "Hello " + name, nil
	})
	hello := pawl.Define("hello", 1, "Greets somebody", greet)

	journal, err := pawl.File("hello.journal")
	if err != nil {
		log.Fatal(err)
	}
	defer journal.Close()
	engine := pawl.New(journal, pawl.Options{Name: "hello"})
	if err := engine.Add(hello); err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		if err := engine.Work(ctx); err != nil {
			log.Print(err)
		}
	}()

	id, err := hello.Start(ctx, engine, "Ada")
	if err != nil {
		log.Fatal(err)
	}
	text, err := hello.Wait(ctx, engine, id)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(text)
}
```

A larger one: a person decides, the program may be stopped at any time in between, and after three days without an answer the refund is refused.

```go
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
```

Both are in [examples](examples) and run as they are, for example `go run ./examples/refund`. Two more: [examples/order](examples/order/main.go) has slow steps, so you can kill it and start it again, and [examples/agent](examples/agent/main.go) has a model with a tool. The package documentation is in the source: `go doc github.com/imranbru99/mastra-alternative-source-code/pawl`.

### The building blocks

| Block | What it does |
| --- | --- |
| `Step(name, f)`, `a.Then(b)` | A function as a step, and one step after another |
| `All`, `Both`, `Each` | At the same time: equal flows, two different ones, one for each item |
| `Branch` with `When`, `Loop` | One of several ways, and round after round |
| `Sleep`, `Until` | Wait for some time or until a moment |
| `OnEvent`, `Engine.Send` | Wait for a message. A message with the same ID counts once |
| `Ask`, `Engine.Answer` | Wait for a person |
| `Tries`, `Timeout`, `Within`, `Undo` | Retries, limits, and what takes a step back |
| `Once`, `Engine.Resolve` | A step that must not be repeated blindly |
| `Private`, `pawl:"secret"` | What does not go to the studio |
| `Engine.Stop`, `Engine.Repeat` | End a run, or start a new one from one of its steps |
| `agent.Agent`, `model.Client`, `model.NewScript` | A model with tools, a service that speaks the OpenAI chat format, written answers for tests |

### What is promised, and what is not

- A step whose result was written down is not called again for that place of the run
- A step that was cut off is called again, with the same `c.Key()`. Send this key to the other side if it can recognise repeated requests
- Between an effect and the moment its result is on disk there is a gap. **No library can close it, and this one does not either.** Use `Once` where a repetition would do harm: the run then stops and asks
- A model request that was out when the program ended may have been paid for. The agent then asks a person and does not send it again by itself, see the package `pawl/agent`
- A step that ignores its context cannot be interrupted
- A run stays with the version of its workflow. If you change the steps without a new version, the engine notices and leaves the run alone

## Connect a program to the studio

Start the demo as described under [Quick start](#quick-start). In the browser, open **Programs**, enter a name under **Connect a program** and press **Get a key**. Then, in a second terminal in the same folder:

```bash
export PAWL_URL=http://127.0.0.1:8080
export PAWL_KEY=pawl_...
go run ./examples/refund
```

Answer under **Waiting for you**, and the program goes on. If the refund was already decided before, delete the file `refund.db` first.

Deliveries are signed with the key, numbered and limited in age. The program accepts requests only for what it offers (`Options.Offer`), and `Options.Allow` can refuse each of them. Outside of this machine the address has to be `https`.


## Business features in every workspace

| Area | What is included |
| --- | --- |
| Public site | Home, features, pricing, about, FAQ, blog, contact, status, API docs, terms, privacy, sitemap |
| Accounts | Sign-up, sign-in, password reset, device list, rate limits |
| Teams | Several workspaces per user, email invitations, seat limits |
| Billing | Plans with enforced limits, invoices, manual payment approval, Stripe Checkout with signed webhooks |
| Support | Ticket threads between customers and staff |
| API | REST API, scoped keys (read-only or read and write), 120 requests a minute per key |
| Data | Search, filters and CSV export for runs, alarm rules and runbooks |
| Administration | Users, workspaces, invoices, support desk, messages, blog, email log, audit log, settings |
| Live updates | Notifications over server-sent events |

## Roles

| Role | Access |
| --- | --- |
| Owner | Everything in the workspace, including plan and payments |
| Manager | Team, programs and their keys, alarm rules, questions for managers, deleting runs, API keys, model connection, activity log |
| Editor | Start, stop and repeat runs, answer questions, settle unknown outcomes, write runbooks |
| Viewer | Read and export runs |
| Support (platform) | Users and workspaces (read), tickets, contact messages |
| Administrator (platform) | The whole installation |

## Quick start

You need Go 1.27 or newer, or Docker.

```bash
git clone https://github.com/imranbru99/mastra-alternative-source-code.git
cd mastra-alternative-source-code
go run . -demo
```

Open http://127.0.0.1:8080 and sign in with `owner@demo.test` and `demo-pass-2026`. The same password works for `admin@`, `support@`, `manager@`, `editor@` and `viewer@demo.test`. The `-demo` flag is for local testing only.

### Production

```bash
cp .env.example .env
# set BASE_URL, ADMIN_EMAIL and ADMIN_PASSWORD in .env
docker compose up -d --build
```

Put a reverse proxy with HTTPS in front of port 8080 and set `TRUST_PROXY=true` in `.env`, so that limits count each visitor and not the proxy. The proxy has to add the visitor's address to `X-Forwarded-For`, and port 8080 should be reachable only through it. Back up the `data` volume: it holds the database and the encryption key.

## Connecting a language model

The studio needs no model. If one is connected, an editor can ask it to explain a failed run; the text is marked as written by a model, and it cannot start, answer or change anything. Any service with an OpenAI-compatible chat interface should fit. The tests use a stand-in, not a real provider.

Your own programs choose their model themselves with `model.Client`. The studio never sees that key.

Set it for the whole server with `LLM_BASE_URL`, `LLM_API_KEY` and `LLM_MODEL`, or per workspace under **Settings**. Keys are stored encrypted with AES-GCM.

To let workspaces use a model on a private address, set `ALLOW_PRIVATE_NETWORK=true`. It is off by default so that users cannot reach your internal network.

## Technology

- Go with the standard library HTTP server, router and templates
- SQLite in WAL mode through a pure Go driver, so there is no CGO and no separate database
- Server-rendered pages with a small amount of plain JavaScript, no front-end build step
- One binary with every template and asset embedded
- PBKDF2 password hashing, cross-origin request protection, content security policy, private-address blocking for outgoing requests

```
main.go              start-up and shutdown
pawl                 the library: workflows, engine, journals
pawl/sqlite          journal for several processes on one machine
pawl/model, agent    model client, written answers, agents with tools
pawl/studio          the connection from a program to the studio
examples             small programs that use the library
internal/wire        the protocol between both
internal/shop        the example shop of the demo
internal/platform    accounts, roles, billing, support, administration, module engine
internal/agent       model client and network safety
internal/app         product modules
web                  templates, styles, scripts
```

Run the checks with `go vet ./... && go test ./...`.

## Known limits

- The journal belongs to one machine. SQLite is for several processes on it, not for a network drive or a cluster. For other databases, write a `pawl.Journal` and check it with the package `pawl/journaltest`.
- On Windows the file journal is not locked against a second process. It was only compiled for Windows and macOS, and tested on Linux.
- Killed processes were tested, a real power cut was not. After that, all depends on whether the disk keeps what it has confirmed.
- Inputs and outputs are JSON, up to 4 MiB each by default. The studio gets longer values cut off.
- Real model providers were not tested, only a stand-in with the same format. Prices of models are what you enter in your program.
- The library is new and its interface can still change. There is no tagged version yet.
- One server process per database. SQLite suits small and medium teams, not multi-server clusters.
- Paid plans last one month and are renewed by a new payment. There is no automatic card renewal.
- The Docker files are provided as a starting point and were not run in the release checks.
- Stripe and email need your own accounts and keys. Test them with your credentials before launch.
- The terms and privacy pages are templates and need legal review.

## License

[MIT](LICENSE)

Pawl is an independent project written from scratch. It is not affiliated with, endorsed by or connected to Mastra or its makers, and contains none of their code. The name Mastra is used only to say what this project is an alternative to.

## Contact

Built and maintained by **Imran Ahmed**. For custom development, installation, integrations or a tailored version of this project:

- Contact: https://imrandev.bd/contact
- Website: https://imrandev.bd
- GitHub: https://github.com/imranbru99
