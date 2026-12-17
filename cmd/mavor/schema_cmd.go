package main

import (
	"encoding/json"
	"strings"

	"github.com/spf13/cobra"
)

type cliSchema struct {
	SchemaVersion        int                `json:"schemaVersion"`
	Name                 string             `json:"name"`
	Version              string             `json:"version"`
	Description          string             `json:"description"`
	ReservedMetaCommands []string           `json:"reservedMetaCommands"`
	Commands             []cliSchemaCommand `json:"commands"`
}

type cliSchemaCommand struct {
	Name    string `json:"name"`
	Group   string `json:"group,omitempty"`
	Short   string `json:"short"`
	Usage   string `json:"usage"`
	Example string `json:"example,omitempty"`
}

func newSchemaCmd(root *cobra.Command) *cobra.Command {
	return &cobra.Command{
		Use:    "__schema",
		Short:  "emit CLI Schema v1 JSON for tool discovery",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			groupTitles := make(map[string]string)
			for _, g := range root.Groups() {
				groupTitles[g.ID] = strings.TrimSuffix(g.Title, ":")
			}

			var cmds []cliSchemaCommand
			for _, c := range root.Commands() {
				if c.Hidden || c.Name() == "help" || c.Name() == "completion" {
					continue
				}
				cmds = append(cmds, cliSchemaCommand{
					Name:    c.Name(),
					Group:   groupTitles[c.GroupID],
					Short:   c.Short,
					Usage:   strings.TrimSpace(c.UseLine()),
					Example: strings.TrimSpace(c.Example),
				})
			}

			out := cliSchema{
				SchemaVersion:        1,
				Name:                 root.Name(),
				Version:              versionString(),
				Description:          root.Short,
				ReservedMetaCommands: []string{"__schema"},
				Commands:             cmds,
			}

			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			return enc.Encode(out)
		},
	}
}
