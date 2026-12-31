// Package pawl runs work that takes seconds or weeks and that must not begin
// from the start when the program is restarted.
//
// A pawl is the catch that stops a ratchet wheel from turning back. A step of a
// workflow is a tooth of that wheel: when it is finished, its result is in the
// journal, and it is not done again.
//
// # Workflows
//
// A step is a function. Step makes a Flow out of it, Then puts another one
// behind it, and Define gives the whole a name and a version:
//
//	greet := pawl.Step("greet", func(c *pawl.Ctx, name string) (string, error) {
//		return "Hello " + name, nil
//	})
//	hello := pawl.Define("hello", 1, "Greets somebody", greet)
//
// All, Both and Each run steps at the same time, Branch chooses a way and Loop
// goes round. Sleep, Until, OnEvent and Ask wait: for a time, for a message, for
// a person. A run that waits needs no goroutine and no memory, and the program
// may be off in the meantime.
//
// # Engines and journals
//
// An Engine continues the runs whose state is in a Journal:
//
//	j, err := pawl.File("work.journal")
//	e := pawl.New(j, pawl.Options{Name: "greeter"})
//	err = e.Add(hello)
//	id, err := hello.Start(ctx, e, "Ada")
//	err = e.Work(ctx) // until ctx ends
//
// Memory is for tests, File is one plain file for one process, and the package
// pawl/sqlite is for several processes on one machine.
//
// # What is promised
//
// When a step has returned without an error and its result was written down, it
// is never called again for that place of that run, whatever happens to the
// program. When the program ends in the middle of a step, the step is called
// again after the restart, with the same Ctx.Key. That is why a step should
// either do no harm when it is repeated, or send the key along.
//
// For steps that can do neither there is the option Once. Such a step is begun
// only one time. If nobody can know whether it had an effect, the run says so and
// waits for Engine.Resolve.
//
// Between the effect of a step and the moment in which its result is on disk,
// there is always a gap. No library can close it. This one does not hide it.
//
// # Errors
//
// An error is tried again after a pause, see Tries. Permanent marks one for which
// that makes no sense, NotDone one of which it is certain that nothing has
// happened, and RetryAfter says how long to wait. A panic ends the step for good
// and the run with it, but not the program. When a run fails, the finished steps
// that have an Undo are undone, the last one first.
//
// # Changing a workflow
//
// Runs keep the version with which they were started. When the steps change, give
// the workflow a new version and add the old one too until its runs are over. The
// engine recognises a workflow whose steps have changed under the same version
// and leaves its runs alone, see Engine.Orphans. Changing only the inside of a
// step function needs no new version.
//
// # Secrets
//
// Mark a field with the tag pawl:"secret", and its value stays on this machine:
// in the studio it is replaced, also where the same text appears in other
// places. The journal itself has it in clear, so protect the file.
package pawl
