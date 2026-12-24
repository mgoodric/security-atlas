// Package status stubs google.golang.org/grpc/status for the fixtures.
package status

import "codes"

func Error(c codes.Code, msg string) error               { return nil }
func Errorf(c codes.Code, format string, a ...any) error { return nil }
