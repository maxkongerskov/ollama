//go:build windows || darwin

package version

var Version string = "0.0.0"

// LlamaCPPVersion is the llama.cpp tag this build was compiled against.
// Set at build time via ldflags from LLAMA_CPP_VERSION file (e.g. "b11724-unsloth-ds41").
var LlamaCPPVersion string
