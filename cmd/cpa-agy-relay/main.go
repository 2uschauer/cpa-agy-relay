package main

import "sync/atomic"

// CPA loads a fresh shadow image for each replacement. Never rebind this
// image's runtime (or its v1 callback table) to another host instance.
var initialized atomic.Bool

func main() {}
