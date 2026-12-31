package pawl

// Watch lets a test see, and end, the program at every point of a step.
func (e *Engine) Watch(f func(string)) { e.test = f }
