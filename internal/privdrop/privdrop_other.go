//go:build !linux

package privdrop

import "errors"

// Drop is only possible on Linux, like capturing.
func Drop([]string) error { return errors.New("only supported on Linux") }
