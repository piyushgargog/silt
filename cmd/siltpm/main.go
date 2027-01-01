package main

import (
	"os"
	"siltpm/internal/siltpm"
)

func main() { os.Exit(siltpm.Main(os.Args[1:])) }
