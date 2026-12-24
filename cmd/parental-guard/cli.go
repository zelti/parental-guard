package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/zelti/parental-guard/internal/adguard"
	"github.com/zelti/parental-guard/internal/config"
)

const (
	subcommandQuerylog   = "querylog"
	defaultQuerylogLimit = 20
	// querylogTimeLayout es la hora que se muestra en la tabla, en la zona horaria configurada.
	querylogTimeLayout = "2006-01-02 15:04:05"
)

// querylogReader es lo único que necesita el subcomando querylog de la API de AdGuard.
type querylogReader interface {
	QueryLog(ctx context.Context, p adguard.QueryLogParams) (adguard.QueryLogPage, error)
}

// querylogOptions son las opciones del subcomando querylog, ya validadas.
type querylogOptions struct {
	limit     int
	olderThan time.Time
	asJSON    bool
}

// runQuerylogCommand ejecuta "parental-guard querylog [flags]" y devuelve el código de salida.
// Escribe el resultado en stdout y los errores en stderr; nunca imprime credenciales.
func runQuerylogCommand(ctx context.Context, cfg config.Config, args []string, stdout, stderr io.Writer) int {
	opts, err := parseQuerylogArgs(args, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	if cfg.AdGuardURL == "" {
		fmt.Fprintln(stderr, "falta ADGUARD_URL: define la URL de la API de AdGuard Home para leer el querylog")
		return 1
	}

	client, err := adguard.New(cfg.AdGuardURL, cfg.AdGuardUser, cfg.AdGuardPassword)
	if err != nil {
		fmt.Fprintf(stderr, "configuración de AdGuard inválida: %v\n", err)
		return 1
	}

	if err := printQuerylog(ctx, client, cfg.Location, opts, stdout); err != nil {
		fmt.Fprintf(stderr, "error al leer el querylog: %v\n", err)
		return 1
	}
	return 0
}

// parseQuerylogArgs lee las flags del subcomando. Con -h devuelve flag.ErrHelp.
func parseQuerylogArgs(args []string, stderr io.Writer) (querylogOptions, error) {
	fs := flag.NewFlagSet(subcommandQuerylog, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "uso: parental-guard querylog [-limit N] [-older-than RFC3339] [-json]")
		fmt.Fprintln(stderr, "Lee el querylog de AdGuard Home (solo lectura).")
		fs.PrintDefaults()
	}

	limit := fs.Int("limit", defaultQuerylogLimit, "número máximo de entradas")
	olderThan := fs.String("older-than", "", "solo entradas anteriores a esta hora (RFC3339, p. ej. 2026-12-24T12:00:00-03:00)")
	asJSON := fs.Bool("json", false, "imprime las entradas como JSON (solo los campos que usa el programa)")

	if err := fs.Parse(args); err != nil {
		return querylogOptions{}, err
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "argumentos inesperados: %s\n", strings.Join(fs.Args(), " "))
		fs.Usage()
		return querylogOptions{}, errors.New("argumentos inesperados")
	}
	if *limit <= 0 {
		fmt.Fprintln(stderr, "-limit debe ser mayor que 0")
		return querylogOptions{}, errors.New("limit inválido")
	}

	opts := querylogOptions{limit: *limit, asJSON: *asJSON}
	if *olderThan != "" {
		t, err := time.Parse(time.RFC3339, *olderThan)
		if err != nil {
			fmt.Fprintf(stderr, "-older-than no es una fecha RFC3339 válida: %q\n", *olderThan)
			return querylogOptions{}, err
		}
		opts.olderThan = t
	}
	return opts, nil
}

// printQuerylog pide una página del querylog y la escribe en w.
func printQuerylog(ctx context.Context, reader querylogReader, loc *time.Location, opts querylogOptions, w io.Writer) error {
	page, err := reader.QueryLog(ctx, adguard.QueryLogParams{OlderThan: opts.olderThan, Limit: opts.limit})
	if err != nil {
		return err
	}

	if opts.asJSON {
		entries := page.Data
		if entries == nil {
			entries = []adguard.QueryLogEntry{}
		}
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(entries)
	}

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "HORA\tCLIENTE\tDOMINIO\tTIPO\tMOTIVO")
	for _, e := range page.Data {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
			e.Time.In(loc).Format(querylogTimeLayout),
			cell(e.Client),
			cell(e.Question.Name),
			cell(e.Question.Type),
			cell(e.Reason),
		)
	}
	return tw.Flush()
}

// cellReplacer quita los separadores de la tabla de valores que vienen de la red (nombres DNS, clientes).
var cellReplacer = strings.NewReplacer("\t", " ", "\n", " ", "\r", " ")

// cell devuelve s apta para una celda de la tabla.
func cell(s string) string {
	return cellReplacer.Replace(s)
}
