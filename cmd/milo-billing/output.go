// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

// outputFormat is the --output flag, refused unless it is a format emit
// knows.
func outputFormat(cmd *cobra.Command) (string, error) {
	format, _ := cmd.Flags().GetString("output")
	switch format {
	case "table", "json", "yaml":
		return format, nil
	}
	return "", usageErrorf("unknown output format %q; use table, json or yaml", format)
}

// emit prints v as JSON or YAML, or calls table for the default format.
// The billing account commands print their summaries, not the API objects:
// a BillingAccount carries contact details, tax IDs and internal product
// codes that have no place in a script's input.
func emit(out io.Writer, format string, v any, table func() error) error {
	switch format {
	case "json":
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		return enc.Encode(v)
	case "yaml":
		data, err := yaml.Marshal(v)
		if err != nil {
			return err
		}
		_, err = out.Write(data)
		return err
	}
	return table()
}

// printTable writes rows under a header, aligned in columns.
func printTable(out io.Writer, header []string, rows [][]string) error {
	tw := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	_, _ = fmt.Fprintln(tw, strings.Join(header, "\t"))
	for _, row := range rows {
		_, _ = fmt.Fprintln(tw, strings.Join(row, "\t"))
	}
	return tw.Flush()
}

// printFields writes label and value pairs, aligned, skipping empty values.
func printFields(out io.Writer, indent string, fields [][2]string) error {
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, f := range fields {
		if f[1] != "" {
			_, _ = fmt.Fprintf(tw, "%s%s:\t%s\n", indent, f[0], f[1])
		}
	}
	return tw.Flush()
}

// dash stands in for a value there isn't one of.
func dash(v string) string {
	if v == "" {
		return "—"
	}
	return v
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
