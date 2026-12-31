package agent_test

import (
	"context"
	"fmt"
	"log"

	"github.com/imranbru99/mastra-alternative-source-code/pawl"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/agent"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/model"
)

func Example() {
	type query struct {
		City string `json:"city" doc:"The name of the city"`
	}
	weather := agent.NewTool("weather", "Looks up the weather", func(_ *pawl.Ctx, q query) (string, error) {
		return "7 degrees and rain in " + q.City, nil
	})
	// In a real program: &model.Client{Base: "http://localhost:11434/v1", Name: "a-model"}
	script := model.NewScript(
		model.Call{Tool: "weather", Args: `{"city": "Oslo"}`},
		"Take an umbrella.",
	)
	helper := agent.Agent{Model: script, Task: "You give advice on clothes.", Tools: []agent.Tool{weather}, Rounds: 4}

	advice := pawl.Define("advice", 1, "", pawl.Step("answer", func(c *pawl.Ctx, question string) (string, error) {
		r, err := helper.Run(c, "helper", "", question)
		return r.Text, err
	}))
	e := pawl.New(pawl.Memory(), pawl.Options{})
	if err := e.Add(advice); err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = e.Work(ctx) }()
	id, _ := advice.Start(ctx, e, "What do I need in Oslo?")
	fmt.Println(advice.Wait(ctx, e, id))
	// Output: Take an umbrella. <nil>
}
