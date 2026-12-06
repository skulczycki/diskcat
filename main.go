// Command diskcat catalogs files into a SQLite database, hashes their
// contents, and reports duplicate files.
package main

import (
	"os"

	"github.com/alecthomas/kong"
)

const version = "0.1.0"

// Globals holds flags shared by every command.
type Globals struct {
	DB string `name:"db" short:"d" default:"diskcat.db" env:"DISKCAT_DB" placeholder:"path" help:"SQLite database file." type:"path"`
}

var cli struct {
	Globals `embed:""`

	Version kong.VersionFlag `name:"version" short:"V" help:"Print version and exit."`

	Scan   scanCmd   `cmd:"" help:"Walk paths and catalog files into the database."`
	Import importCmd `cmd:"" help:"Import files from other diskcat databases."`
	Dupes  dupesCmd  `cmd:"" help:"List groups of duplicate files."`
	Stats  statsCmd  `cmd:"" help:"Summarize the database."`
}

func main() {
	k, err := kong.New(&cli,
		kong.Name("diskcat"),
		kong.Description("Catalog files into SQLite, hash them, and find duplicates."),
		kong.Vars{"version": version},
		kong.UsageOnError(),
	)
	k.FatalIfErrorf(err)
	ctx, err := k.Parse(os.Args[1:])
	k.FatalIfErrorf(err)
	ctx.FatalIfErrorf(ctx.Run(&cli.Globals))
}
