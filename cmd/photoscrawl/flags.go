package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/openclaw/crawlkit/output"
	"github.com/openclaw/photoscrawl/internal/archive"
)

type commandFlags struct {
	*flag.FlagSet
	paths    *archive.Paths
	database string
	json     bool
	format   string
}

func newCommandFlags(name string, paths *archive.Paths) *commandFlags {
	flags := &commandFlags{FlagSet: flag.NewFlagSet(name, flag.ContinueOnError), paths: paths}
	flags.SetOutput(os.Stderr)
	flags.BoolVar(&flags.json, "json", false, "write JSON")
	flags.StringVar(&flags.format, "format", "", "output format")
	if paths != nil {
		flags.StringVar(&flags.database, "db", "", "photos.sqlite path")
	}
	return flags
}

func (flags *commandFlags) parse(args []string, flagsOnly bool) (output.Format, error) {
	if err := parseFlags(flags.FlagSet, args); err != nil {
		return "", output.UsageError{Err: err}
	}
	if flagsOnly && flags.NArg() != 0 {
		return "", output.UsageError{Err: errors.New(flags.Name() + " takes flags only")}
	}
	if flags.paths != nil && flags.database != "" {
		flags.paths.Database = flags.database
	}
	return output.Resolve(flags.format, flags.json)
}

type missingValue struct{ name string }

func (e missingValue) Error() string { return "--" + e.name + " requires a non-blank value" }

func looksLikeOption(fs *flag.FlagSet, arg string) bool {
	if !strings.HasPrefix(arg, "-") || arg == "-" {
		return false
	}
	name, _, _ := strings.Cut(arg[1:], "=")
	return strings.HasPrefix(name, "-") || name == "h" || name == "help" || fs.Lookup(name) != nil
}

// Check every occurrence before flag.Parse replaces repeated values or
// consumes the next option as a string. Use = for literal flag-like values.
func parseFlags(fs *flag.FlagSet, args []string) error {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") || arg == "--" || arg == "-" {
			break
		}
		name, value, inline := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-"), "=")
		f := fs.Lookup(name)
		if f == nil {
			break
		}
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
			continue
		}
		if !inline {
			i++
			if i == len(args) || looksLikeOption(fs, args[i]) {
				return missingValue{name}
			}
			value = args[i]
		}
		if name == "title" || name == "format" {
			continue
		}
		if strings.TrimSpace(value) == "" || name == "models" && len(splitList(value)) == 0 {
			if name == "local-model-max-tokens" {
				return fmt.Errorf("--%s requires a positive integer", name)
			}
			return missingValue{name}
		}
	}
	return fs.Parse(args)
}
