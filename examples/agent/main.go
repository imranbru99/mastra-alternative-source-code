// Command agent lets a model answer a question with a tool. Without MODEL_URL
// it plays written answers, so it works without any service.
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/imranbru99/mastra-alternative-source-code/pawl"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/agent"
	"github.com/imranbru99/mastra-alternative-source-code/pawl/model"
)

type query struct {
	Plant string `json:"plant" doc:"The name of the plant, in English"`
}

func main() {
	sowing := agent.NewTool("sowing_month", "Looks up in which month a plant is sown", func(_ *pawl.Ctx, q query) (string, error) {
		months := map[string]string{"tomato": "March", "basil": "April", "poppy": "September"}
		if m, ok := months[q.Plant]; ok {
			return m, nil
		}
		return "", fmt.Errorf("%s is not in the list", q.Plant)
	})

	var m model.Model = model.NewScript(
		model.Call{Tool: "sowing_month", Args: `{"plant": "tomato"}`},
		"Sow tomatoes in March, indoors on a bright window.",
	)
	if url := os.Getenv("MODEL_URL"); url != "" {
		m = &model.Client{Base: url, Name: os.Getenv("MODEL_NAME"), Key: os.Getenv("MODEL_KEY")}
	}
	gardener := agent.Agent{Model: m, Task: "You answer questions about sowing in two sentences. Look up the month.", Tools: []agent.Tool{sowing}, Rounds: 5}

	advice := pawl.Define("advice", 1, "Answers a question about plants", pawl.Step("answer", func(c *pawl.Ctx, question string) (agent.Result, error) {
		return gardener.Run(c, "gardener", "", question)
	}))
	engine := pawl.New(pawl.Memory(), pawl.Options{Name: "garden"})
	if err := engine.Add(advice); err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		if err := engine.Work(ctx); err != nil {
			log.Print(err)
		}
	}()
	id, err := advice.Start(ctx, engine, "When do I sow tomatoes?")
	if err != nil {
		log.Fatal(err)
	}
	out, err := advice.Wait(ctx, engine, id)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s\n(%d requests)\n", out.Text, out.Used.Requests)
}
