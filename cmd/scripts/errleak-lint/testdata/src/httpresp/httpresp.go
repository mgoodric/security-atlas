// Package httpresp is a fixture stand-in for internal/api/httpresp.
package httpresp

import "net/http"

func WriteError(w http.ResponseWriter, code int, msg string) {}
