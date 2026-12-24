package a

import (
	"errors"
	"fmt"
	"net/http"

	"codes"
	"status"
)

func writeAuthError(w http.ResponseWriter, code int, msg string)      {}
func writeAttestError(w http.ResponseWriter, code int, msg string)    {}
func writeAssignError(w http.ResponseWriter, code int, msg string)    {}
func writeSavedViewError(w http.ResponseWriter, code int, msg string) {}

// LeakThroughPackageWriters covers the other per-package writers.
func LeakThroughPackageWriters(w http.ResponseWriter) {
	err := errors.New("x")
	writeAuthError(w, http.StatusBadGateway, "op: "+err.Error())                  // want `writeAuthError at 5xx status`
	writeAttestError(w, http.StatusInternalServerError, "op: "+err.Error())       // want `writeAttestError at 5xx status`
	writeAssignError(w, http.StatusInternalServerError, "op: "+err.Error())       // want `writeAssignError at 5xx status`
	writeSavedViewError(w, http.StatusInternalServerError, "op: "+err.Error())    // want `writeSavedViewError at 5xx status`
	writeAuthError(w, http.StatusInternalServerError, fmt.Sprintf("op: %v", err)) // want `writeAuthError at 5xx status`
}

// LeakThroughGRPCStatus covers gRPC Internal statuses.
func LeakThroughGRPCStatus() {
	err := errors.New("x")
	_ = status.Errorf(codes.Internal, "op: %v", err) // want `codes.Internal reflects`
	_ = status.Error(codes.Internal, err.Error())    // want `codes.Internal reflects`
}

// GRPCAllowed is not a server fault, or carries no error.
func GRPCAllowed() {
	err := errors.New("x")
	_ = status.Error(codes.InvalidArgument, err.Error())
	_ = status.Error(codes.Internal, "internal error")
}
