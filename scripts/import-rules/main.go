// Command import-rules validates and imports a TableFold YAML sharding rule pack into local SQLite
// for one or all saved connections, immediately re-folding cached catalogs without hitting remote DBs.
//
// Example:
//
//	go run ./scripts/import-rules --file ~/.tablefold/my-rules.yaml
//	go run ./scripts/import-rules --file ~/.tablefold/my-rules.yaml --conn conn-123 --schema app_db
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/haloka/TableFold/internal/app"
	"github.com/haloka/TableFold/internal/driver"
)

func main() {
	filePath := flag.String("file", "", "Path to YAML rule pack file (required)")
	connID := flag.String("conn", "", "Target connection ID (optional; defaults to all saved connections)")
	schema := flag.String("schema", "", "Target database/schema name (required if connection has no default database)")
	routeProbe := flag.String("probe", "", "Optional route probe formatted as '@logical:k1=v1,k2=v2;...'")
	flag.Parse()

	if strings.TrimSpace(*filePath) == "" {
		log.Fatal("--file is required")
	}
	raw, err := os.ReadFile(*filePath)
	if err != nil {
		log.Fatalf("read %s: %v", *filePath, err)
	}

	svc, err := app.NewTableFoldService("desktop", "0.1.0")
	if err != nil {
		log.Fatalf("init TableFold service: %v", err)
	}
	defer svc.Close()

	conns, err := svc.ListConnections()
	if err != nil {
		log.Fatalf("list connections: %v", err)
	}
	if len(conns) == 0 {
		log.Fatal("no saved connections found in local store")
	}

	matched := 0
	for _, c := range conns {
		if *connID != "" && c.ID != *connID {
			continue
		}
		matched++
		targetSchema := strings.TrimSpace(*schema)
		if targetSchema == "" {
			if strings.TrimSpace(c.Database) != "" {
				targetSchema = strings.TrimSpace(c.Database)
			} else if len(c.Databases) > 0 && strings.TrimSpace(c.Databases[0]) != "" {
				targetSchema = strings.TrimSpace(c.Databases[0])
			} else if c.Dialect == driver.DialectSQLite {
				targetSchema = "main"
			} else if c.Dialect == driver.DialectPostgres {
				targetSchema = "public"
			}
		}
		if targetSchema == "" {
			log.Fatalf("connection %s (%s) has no default database; pass --schema <db_name>", c.Name, c.ID)
		}
		pack, err := svc.SaveRulePackYAML(c.ID, targetSchema, string(raw))
		if err != nil {
			log.Fatalf("save rule pack for %s (%s) schema %s: %v", c.Name, c.ID, targetSchema, err)
		}
		fmt.Printf("Imported %d rules (%s) into %s (%s) / %s\n", len(pack.Rules), pack.Name, c.Name, c.ID, targetSchema)

		if *schema != "" {
			groups, err := svc.ListGroups(c.ID, targetSchema)
			if err != nil {
				log.Fatalf("list groups: %v", err)
			}
			fmt.Printf("Schema %s: %d total folded groups\n", targetSchema, len(groups))
			for _, g := range groups {
				if g.Kind == "rule" {
					var params []string
					if g.Route != nil {
						params = g.Route.Params
					}
					fmt.Printf("  [RULE] %-38s count=%-6d template=%-42s params=%v\n", g.Key, g.Count, g.TemplateName, params)
				}
			}
			if strings.TrimSpace(*routeProbe) != "" {
				for _, item := range strings.Split(*routeProbe, ";") {
					item = strings.TrimSpace(item)
					if item == "" {
						continue
					}
					parts := strings.SplitN(item, ":", 2)
					logical := strings.TrimSpace(parts[0])
					params := map[string]string{}
					if len(parts) == 2 {
						for _, kv := range strings.Split(parts[1], ",") {
							kvp := strings.SplitN(strings.TrimSpace(kv), "=", 2)
							if len(kvp) == 2 && strings.TrimSpace(kvp[0]) != "" {
								params[strings.TrimSpace(kvp[0])] = strings.TrimSpace(kvp[1])
							}
						}
					}
					res, err := svc.PreviewRoute(app.RoutePreviewRequest{
						ConnID:       c.ID,
						Schema:       targetSchema,
						LogicalTable: logical,
						Params:       params,
					})
					if err != nil {
						log.Fatalf("probe %s %v failed: %v", logical, params, err)
					}
					fmt.Printf("  PROBE %-36s %v -> hits=%d/%d tables=%v\n", logical, params, res.HitCount, res.TotalShards, res.Tables)
				}
			}
		}
	}
	if matched == 0 {
		log.Fatalf("connection %q not found", *connID)
	}
}
