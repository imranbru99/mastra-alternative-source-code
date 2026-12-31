// Command hello runs one small workflow, with a journal in a plain file.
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
