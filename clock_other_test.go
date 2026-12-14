//go:build !windows

package main

import "time"

var epoch = time.Now()

func sampleTime() time.Duration { return time.Since(epoch) }
