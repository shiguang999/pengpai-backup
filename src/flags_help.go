package main

import "flag"

// errFlagHelp lets main distinguish `-h/--help` (exit 0) from a bad flag.
var errFlagHelp = flag.ErrHelp
