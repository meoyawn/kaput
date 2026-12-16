// Runs into errors and tells the kaput server at the address given: what the server's own tests run to see a Go
// program's reports arrive. With -crash it keeps its crash output in the file named, reporting the crash kept there
// before; with -die it then dies of a panic in a goroutine; with -shutdown it gives up sending after that long.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"

	kaput "github.com/meoyawn/kaput/sdk/go"
)

func main() {
	crash := flag.String("crash", "", "the file to keep crash output in")
	die := flag.Bool("die", false, "die of a panic in a goroutine")
	shutdown := flag.Duration("shutdown", 0, "how long to keep sending once done")
	flag.Parse()
	server, err := url.Parse(flag.Arg(0))
	if err != nil {
		log.Fatal(err)
	}
	reporter := kaput.New(server, kaput.Options{
		Source: "example", Platform: "linux", Version: "1.2.3", Build: "abc1234", System: "Go",
	})
	if *crash != "" {
		if err := reporter.CrashOutput(*crash); err != nil {
			log.Fatal(err)
		}
	}
	if *die {
		done := make(chan int)
		go func() { done <- total(nil) }()
		<-done
	}
	home, err := os.UserHomeDir()
	if err != nil {
		log.Fatal(err)
	}
	for range 3 {
		_, err := os.Open(filepath.Join(home, "kaput-example", "basket.json"))
		reporter.Report(fmt.Errorf("load basket: %w", err), kaput.Details{Place: "basket: loading"})
	}
	pay(reporter)
	if *shutdown == 0 {
		reporter.Close()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), *shutdown)
	defer cancel()
	reporter.Shutdown(ctx)
}

// pay reports a panic it recovered, with the stack where the program panicked.
func pay(reporter *kaput.Kaput) {
	defer func() {
		if recovered := recover(); recovered != nil {
			reporter.Report(fmt.Errorf("%v", recovered), kaput.Details{
				Type: "panic", Place: "checkout: paying", Unhandled: true, Stack: debug.Stack(),
			})
		}
	}()
	checkout(0)
}

func checkout(basket int) {
	if basket == 0 {
		panic("the basket is empty")
	}
}

func total(prices []int) int {
	return prices[3]
}
