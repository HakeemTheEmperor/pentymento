// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Toluwalase Akinyemi

// Command harness runs Pentymento's macro benchmarks (PRD 10.3) and turns
// their raw results into the published tables and the README's "By the
// numbers". It runs on the documented benchmark machine, prepared by
// bench/bootstrap.sh, as root:
//
//	harness setup                 create the roles, users and repositories
//	harness run --out <dir>       run the benchmarks; raw results go to <dir>/raw.jsonl
//	harness report --in <dir>     write <dir>/summary.md and README.md's "By the numbers"
//
// upload and download stream stdin to and from the bucket, so the
// baseline's pipeline (pg_dump | gzip | upload) is measured whole.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	switch os.Args[1] {
	case "setup":
		err = cmdSetup(ctx, os.Args[2:])
	case "run":
		err = cmdRun(ctx, os.Args[2:])
	case "report":
		err = cmdReport(os.Args[2:])
	case "upload":
		err = cmdUpload(ctx, os.Args[2:])
	case "download":
		err = cmdDownload(ctx, os.Args[2:])
	case "mkbucket":
		err = cmdMakeBucket(ctx, os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "✗", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: harness setup|run|report|upload|download [flags]; see bench/README.md")
	os.Exit(2)
}
