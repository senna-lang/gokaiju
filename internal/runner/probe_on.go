//go:build (darwin || linux) && fastestprobe

package runner

// fastestProbe is the compile-time switch for the fastest-first screen.
// The fastestprobe build turns it on for the experimental tool only.
const fastestProbe = true
