//go:build wasip1

package sandbox

// Tools is empty in the module of the workspace: the page registers the
// tools, the server names them.
func Tools() []string { return nil }
