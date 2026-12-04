//go:build !race

package rendezvous

// raceEnabled is true when the race detector is on. It changes allocation
// sizes, so heap measurements are skipped under it.
const raceEnabled = false
