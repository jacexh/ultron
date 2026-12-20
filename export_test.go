package ultron

// WithSnapshot hands f the function that queries the Report of the Run in
// progress, as the REST interface will.
func WithSnapshot(f func(query func() *Report)) Option {
	return func(c *config) { c.onController = func(ctl *controller) { f(ctl.snapshot) } }
}
