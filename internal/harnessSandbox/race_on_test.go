//go:build race

package harnessSandbox

// raceEnabled is set under the race detector, where every sandboxed command
// starts the instrumented test binary as its relay and runs far slower.
const raceEnabled = true
