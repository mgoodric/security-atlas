package main

import "errors"

// errAppDSNRequired stops the boot when a database is configured without the
// application DSN.
var errAppDSNRequired = errors.New("DATABASE_URL_APP is now required: " +
	"DATABASE_URL is set but DATABASE_URL_APP is missing or empty. " +
	"Set DATABASE_URL_APP to the atlas_app connection string")

// errSameDSN stops the boot when the application and migration DSNs are one.
var errSameDSN = errors.New("DATABASE_URL_APP and DATABASE_URL are the same " +
	"connection string. Set DATABASE_URL_APP to the atlas_app connection and " +
	"DATABASE_URL to the atlas_migrate connection")

// appDSN returns the DSN of the application pool. With neither variable set
// there is no database, and it returns "" and no error.
func appDSN(getenv func(string) string) (string, error) {
	if dsn := getenv("DATABASE_URL_APP"); dsn != "" {
		if dsn == getenv("DATABASE_URL") {
			return "", errSameDSN
		}
		return dsn, nil
	}
	if getenv("DATABASE_URL") != "" {
		return "", errAppDSNRequired
	}
	return "", nil
}
