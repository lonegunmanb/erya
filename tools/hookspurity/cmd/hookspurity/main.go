package main

import (
	"github.com/lonegunmanb/erya/tools/hookspurity"
	"golang.org/x/tools/go/analysis/singlechecker"
)

func main() {
	singlechecker.Main(hookspurity.Analyzer)
}
