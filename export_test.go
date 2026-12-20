package ultron

// VirtualUserIndex exposes the index of the Virtual User running an Attack
// to the tests, until the public accessor exists.
var VirtualUserIndex = virtualUserIndex

// WithSnapshot hands f the function that queries the Report of the Run in
// progress, as the REST interface will.
func WithSnapshot(f func(query func() *Report)) Option {
	return func(c *config) { c.onController = func(ctl *controller) { f(ctl.snapshot) } }
}

// WithSchedulerStall has the Open Model scheduler call f each time it wakes
// up, before it reads the clock, so that a test can make the Worker late.
func WithSchedulerStall(f func()) Option {
	return func(c *config) { c.beforeDispatch = f }
}
