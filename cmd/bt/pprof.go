//go:build pprof

package main

import (
	"cmp"
	"net/http"
	_ "net/http/pprof"
	"os"
)

func init() { go http.ListenAndServe(cmp.Or(os.Getenv("BT_PPROF"), "localhost:6061"), nil) }
