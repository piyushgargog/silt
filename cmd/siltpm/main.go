package main

import (
	"github.com/piyushgargog/silt/internal/siltpm"
	"os"
)

func main() { os.Exit(siltpm.Main(os.Args[1:])) }
