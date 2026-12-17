//go:build windows

package tunnel

import "os"

func notifyResize(chan<- os.Signal) {}
