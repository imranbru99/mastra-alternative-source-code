package app

import "github.com/imranbru99/mastra-alternative-source-code/internal/platform"

// Brand is the product description used on every page.
var Brand = platform.Brand{
	Name: "Pawl", Tagline: "Durable work for Go programs, and a studio to watch it",
	Description: "Pawl is a small Go library for workflows and agents that survive a crash, and a self-hosted studio that shows what each run did. A finished step is never repeated.",
	Repo:        "https://github.com/imranbru99/mastra-alternative-source-code",
	Features: []platform.Feature{
		{Icon: "layers", Title: "Workflows are plain Go", Text: "Steps are functions with types. Put them in a row, side by side, once for each element, into a branch or a loop. The compiler checks that they fit."},
		{Icon: "shield", Title: "A finished step stays finished", Text: "Every result is on disk before the next step begins. Pull the plug anywhere: the run goes on after the last finished step."},
		{Icon: "clock", Title: "Waits that outlast the program", Text: "Wait two weeks, for a message, or for a person. Nothing has to run in the meantime, and nothing is lost when it does not."},
		{Icon: "help", Title: "Unknown is a real answer", Text: "If the program dies while a payment is out, nobody knows whether it worked. Such a step is not repeated. A person decides."},
		{Icon: "out", Title: "Undoing in the right order", Text: "Give a step an undo. When a later one fails for good, the finished ones are undone from the last to the first."},
		{Icon: "brain", Title: "Agents with limits", Text: "Let a model use your functions as tools, with a limit on rounds and money. Each request is in the journal, so a restart does not pay for it again."},
		{Icon: "list", Title: "The run, second by second", Text: "The drawing of the workflow, bars for each step, input and output, tries, pauses, waits and the moment when the program died."},
		{Icon: "users", Title: "People answer in the browser", Text: "A question of a run becomes a form, made from the Go type of the answer. You can keep a question for managers."},
		{Icon: "play", Title: "Start, stop, repeat", Text: "Start a run with a form, stop it with or without undoing, or repeat it from the step where it went wrong."},
		{Icon: "search", Title: "Find and compare", Text: "Search in inputs, outputs and errors of all runs. Put two runs side by side and see the first step where they differ."},
		{Icon: "bell", Title: "Alarms and runbooks", Text: "Be told when a run fails, is slow, costs too much or stands still. The note on what to do is shown beside the failure."},
		{Icon: "key", Title: "The program calls, never the studio", Text: "No port to open. The studio cannot run code. It asks for what your program offers, and your program can say no."},
	},
	FAQ: []platform.QA{
		{Q: "Do I need the studio?", A: "No. The library works alone, with a journal in one SQLite file or in a plain file. The studio is for people who want to see runs, answer questions and get alarms."},
		{Q: "Do I need a language model?", A: "No. Workflows, journal and studio have nothing to do with models. If you want an agent, connect any service with an OpenAI-compatible address, or a local one. For tests there is a stand-in that plays written answers."},
		{Q: "What exactly is promised after a crash?", A: "A step whose result is in the journal is never called again for that place of that run. A step that was cut off in the middle is called again, with the same key, so that services can recognise it. A step marked with Once is not called again: the run waits until a person has said what became of it."},
		{Q: "Is that “exactly once”?", A: "No, and nobody can promise that for the world outside of the program. What can be done is to know the difference between finished, not begun and unknown, and to never hide the third."},
		{Q: "What happens when the studio is down?", A: "The program works on. When the studio is back, it gets everything that has happened since, in order and once. Questions can be answered from your own code in the meantime."},
		{Q: "Can the studio run code in my program?", A: "No. It can ask for five things: start a workflow, answer, decide, stop and repeat. Your program chooses which of them it offers, and a function of yours can look at each request and refuse it."},
		{Q: "What does the studio get to see?", A: "Inputs, outputs, errors and notes. Fields that you mark as secret are replaced before they leave the program, and so are their values when they appear in other places. Steps can be kept private as a whole."},
		{Q: "Can several processes share the work?", A: "Yes, on one machine with the SQLite journal. When one of them dies, another one goes on with its runs. For several machines you would write a journal for your database. A test suite for journals is part of the library."},
		{Q: "What if I change a workflow while runs are open?", A: "Give it a new version and keep the old one until its runs are over. If a new version can take over runs of an old one, say so. Runs without fitting code are left alone and shown."},
		{Q: "Is it connected to Mastra?", A: "No. Pawl is independent software for a different language. It shares the idea of workflows and agents in code with a studio beside them. It is not made or endorsed by the authors of Mastra."},
	},
	Plans: []platform.Plan{
		{Key: "free", Name: "Bench", Blurb: "For one program.", Limits: map[string]int64{"programs": 1, "runs": 500, "days": 14, "seats": 3}, Perks: []string{"1 program", "500 runs a month", "Runs are kept for 14 days", "3 members"}},
		{Key: "team", Name: "Workshop", Blurb: "For a team with several services.", Price: 2400, Limits: map[string]int64{"programs": 10, "runs": 25000, "days": 90, "seats": 20}, Perks: []string{"10 programs", "25,000 runs a month", "Runs are kept for 90 days", "20 members"}},
		{Key: "large", Name: "Works", Blurb: "For organisations.", Price: 8900, Limits: map[string]int64{"programs": -1, "runs": -1, "days": -1, "seats": -1}, Perks: []string{"Unlimited programs", "Unlimited runs", "Kept as long as you like", "Unlimited members"}},
	},
	Nav: []platform.NavItem{
		{Href: "/app/waiting", Label: "Waiting for you", Icon: "help", Min: "viewer"}, {Href: "/app/history", Label: "Runs", Icon: "list", Min: "viewer"}, {Href: "/app/flows", Label: "Workflows", Icon: "layers", Min: "viewer"}, {Href: "/app/alarms", Label: "Alarms", Icon: "bell", Min: "viewer"},
		{Href: "/app/alarm_rules", Label: "Alarm rules", Icon: "gear", Min: "viewer"}, {Href: "/app/runbooks", Label: "Runbooks", Icon: "book", Min: "viewer"}, {Href: "/app/programs", Label: "Programs", Icon: "cpu", Min: "viewer"},
	},
	Metrics: map[string]string{"runs": "runs"},
	About: []string{
		"A pawl is the small catch that stops a ratchet wheel from turning back. You hear it when a winch is wound: after each click the load can only go up. That is the whole idea of this software. A step that is finished has clicked, and nothing turns it back, no crash, no restart and no second process.",
		"Most programs that do long work are honest about success and silent about the rest. They try again and hope. We think that a tool for such work should say three things clearly: this is done, this has not begun, and about this one nobody knows. The third is the reason why the studio exists. Somebody has to decide, and that somebody needs to see what happened.",
	},
	DocsIntro: "The library is documented in its Go packages and in the README. This page is about the web API of the studio: start workflows and read runs from other programs. Questions are answered by people in the browser, never through the API.",
	Post: platform.Post{
		Title:   "Three answers to “did it work?”",
		Summary: "Why trying again is sometimes the mistake, and how to write a step that can be cut off anywhere.",
		Body: `A program sends a payment and dies. After the restart it finds a note: payment begun. Did it work?

Most code knows two answers, yes and no, and picks no. It sends the payment again. Most of the time that is right, because most of the time the program died before anything was sent. On the other days a customer pays twice, and the log says that everything went well.

There are three answers. Done: the confirmation is on disk. Not begun: the note is not there, or the other side has clearly refused. Unknown: the request may have left the house. It helps to treat the third as a state of its own, with a name, and not as a kind of failure.

What can you do about unknown? The best thing is to make it harmless. Many services take a key along with the request and recognise it when it comes again. Then you can simply repeat, as long as the key is the same each time. It must not be made with a random number inside of the step, because after the restart that would be another number. It has to come from the run and the place in the run.

Where a service has no such key, look before you repeat. Ask for the payments of order 1045. If there is one, you are done.

And where you can neither send a key nor look, stop. This is the hard part, because stopping feels like a defect. But a run that waits with the question “we asked for 29.00 euros and never got an answer, was it taken?” costs a person half a minute. A payment that was taken twice costs a phone call, a refund and some trust.

Three small habits make this easier. Put one effect into one step: a step that takes the money and sends the letter cannot be repeated for the letter alone. Write the result down before you do the next thing, not at the end. And tell errors apart: “connection refused” means not begun, “the card was declined” means do not try again, and “timeout” means unknown.

You can test all of this without waiting for a bad day. Kill your own program in the middle of a step, start it again and look at what it does. If you are nervous before you press the key, that is the step to look at.`,
	},
}
