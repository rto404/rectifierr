// Command rectifierr is the desktop/server entry point. Implementation lives
// in internal/app so the binary stays a thin wrapper around a testable package.
package main

import "rectifierr/internal/app"

func main() {
	app.Run()
}
