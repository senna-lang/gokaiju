//go:build (darwin || linux) && !fastestprobe

package runner

// fastestProbe is the compile-time switch for the fastest-first screen.
// The default build leaves it off, so Test's decision is unchanged.
const fastestProbe = false
