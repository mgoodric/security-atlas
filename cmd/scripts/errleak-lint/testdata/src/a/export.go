package a

import (
	"errors"
	"net/http"

	"httpresp"
)

func exportWriteError(w http.ResponseWriter, code int, msg string)        {}
func samplesExportWriteError(w http.ResponseWriter, code int, msg string) {}
func writeExportError(w http.ResponseWriter, code int, msg string)        {}

// LeakThroughExportHelpers covers the export handlers' own writers.
func LeakThroughExportHelpers(w http.ResponseWriter) {
	err := errors.New("x")
	exportWriteError(w, http.StatusInternalServerError, "list: "+err.Error())        // want `exportWriteError at 5xx status`
	samplesExportWriteError(w, http.StatusInternalServerError, "list: "+err.Error()) // want `samplesExportWriteError at 5xx status`
	writeExportError(w, http.StatusInternalServerError, "list: "+err.Error())        // want `writeExportError at 5xx status`
}

// LeakThroughSharedWriter covers the qualified httpresp.WriteError.
func LeakThroughSharedWriter(w http.ResponseWriter) {
	err := errors.New("x")
	httpresp.WriteError(w, http.StatusInternalServerError, err.Error()) // want `WriteError at 5xx status`
}

// LeakThroughErrorString covers error text first copied into a string.
func LeakThroughErrorString(w http.ResponseWriter) {
	queryErr := errors.New("x").Error()
	httpresp.WriteError(w, http.StatusInternalServerError, "list: "+queryErr) // want `WriteError at 5xx status`
}

// SharedWriterAt4xx is allowed.
func SharedWriterAt4xx(w http.ResponseWriter) {
	err := errors.New("x")
	httpresp.WriteError(w, http.StatusBadRequest, err.Error())
}
