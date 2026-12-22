// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

// Command loadtrace turns a public recording of a load into trace files of
// other load, which the simulator replays on a grid connection.
//
//	go run ./hack/demo/loadtrace list    -source charging-station -file Measurement_data.xlsx
//	go run ./hack/demo/loadtrace convert -source charging-station -file Measurement_data.xlsx
//	go run ./hack/demo/loadtrace list    -source office -file electricity.csv -building NAME
//	go run ./hack/demo/loadtrace convert -source office -file electricity.csv -building NAME
//	go run ./hack/demo/loadtrace list    -source apartment-garage -file "Dataset 5_AMS data from garage Bl2.csv"
//	go run ./hack/demo/loadtrace convert -source apartment-garage -file "Dataset 5_AMS data from garage Bl2.csv"
//
// list prints one line per day of the recording: its energy as hours at the
// peak, and why it is unfit when it is. convert writes three trace files
// to testdata/traces, each chosen by a rule: the typical weekday, the
// busiest day, and the typical week of seven days from a Monday.
//
// Every source keeps its own step: one row of a trace file is one reading
// of the source, or the sum of the source's readings of that moment, and
// nothing is worked out between two readings. A day with a gap in its
// source is unfit and is never filled. The peak the fractions are of is the
// 99.9th percentile of the whole series; a reading above it is written as
// 1, and the trace file says how many of its rows are.
//
// No source is downloaded: -file names a local copy, which is not in the
// repository. station.go, office.go and apartments.go say where each is from.
//
// It uses the standard library only.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "loadtrace:", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	if len(args) == 0 || (args[0] != "list" && args[0] != "convert") {
		return errors.New("usage: loadtrace list | convert [-out DIR], each with " +
			"-source charging-station -file Measurement_data.xlsx | -source office -file electricity.csv -building NAME | " +
			"-source apartment-garage -file \"Dataset 5_AMS data from garage Bl2.csv\"")
	}
	fs := flag.NewFlagSet("loadtrace "+args[0], flag.ContinueOnError)
	source := fs.String("source", "", "where the days are from: charging-station, a public fast charging station in Switzerland; "+
		"office, one office building of the Building Data Genome Project 2; "+
		"or apartment-garage, the smart meter of an apartment garage in Norway")
	file := fs.String("file", "", "a local copy of the source's file, which is not downloaded")
	building := fs.String("building", "", "-source office: the building's column in the file")
	outDir := fs.String("out", "testdata/traces", "convert: the directory the trace files are written to")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *file == "" {
		return errors.New("-file: a local copy of the source's file is required")
	}
	var (
		rec *recording
		err error
	)
	switch *source {
	case "charging-station":
		rec, err = loadStation(*file)
	case "office":
		rec, err = loadOffice(*file, *building)
	case "apartment-garage":
		rec, err = loadApartments(*file)
	default:
		return fmt.Errorf("-source %q: want charging-station, office or apartment-garage", *source)
	}
	if err != nil {
		return err
	}
	if args[0] == "list" {
		return rec.list(out)
	}
	return rec.convert(out, *outDir)
}
