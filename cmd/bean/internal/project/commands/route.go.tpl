{{ .Copyright }}
package commands

import (
    "encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"{{ .PkgPath }}/routers"
	
	"github.com/getsentry/sentry-go"
	"github.com/olekukonko/tablewriter"
	"github.com/retail-ai-inc/bean/v3"
	"github.com/retail-ai-inc/bean/v3/config"
	"github.com/spf13/cobra"
)

var (
	// routeCmd represents the `route` command.
	routeCmd = &cobra.Command{
		Use:   "route [command]",
		Short: "This command requires a sub command parameter.",
		Long:  "",
	}
)

var (
	// listCmd represents the route list command.
	listCmd = &cobra.Command{
		Use:   "list",
		Short: "Display the route list.",
		Long:  `This command will display all the URI listed in route.go file.`,
		RunE:  routeList,
	}
)

var isJsonOutput bool

func init() {
	routeCmd.AddCommand(listCmd)
	listCmd.Flags().BoolVarP(&isJsonOutput, "json", "j", false, "will ouput the result in json")
	rootCmd.AddCommand(routeCmd)
}

func routeList(cmd *cobra.Command, args []string) error {
	// Just initialize a plain sentry client option structure if sentry is on.
	if config.Bean.Sentry.On {
		config.Bean.Sentry.ClientOptions = &sentry.ClientOptions{
			Debug:       false,
			Dsn:         config.Bean.Sentry.Dsn,
			Environment: config.Bean.Environment,
		}
	}

	// Create a bean object
	b, err := bean.New()
	if err != nil {
		return fmt.Errorf("initialize bean: %w", err)
	}

	// Create an empty database dependency.
	b.DBConn = &bean.DBDeps{}

	// Init different routes. No database connection for route list command
	if err := routers.Init(b, true); err != nil {
		return fmt.Errorf("initialize routes: %w", err)
	}

	// Consider the allowed methods to display only URI path that's support it.
	allowedMethod := config.Bean.HTTP.AllowedMethod

	jsonOutput := make([]map[string]interface{}, 0)

	table := tablewriter.NewWriter(os.Stdout)
	table.Header("Path", "Method", "Handler")

	for _, r := range b.Echo.Router().Routes() {

		// Do not output internal library-related handler info
		if strings.Contains(r.Name, "glob..func1") || strings.Contains(r.Name, ".init.func1") {
			continue
		}

		// XXX: IMPORTANT - `allowedMethod` has to be a sorted slice.
		i := sort.SearchStrings(allowedMethod, r.Method)

		if i >= len(allowedMethod) || allowedMethod[i] != r.Method {
			continue
		}

		row := []string{r.Path, r.Method, strings.TrimSuffix(r.Name, "-fm")}
		jsonOutput = append(jsonOutput, map[string]interface{}{
			"path":   r.Path,
			"method": r.Method,
			"name":   strings.TrimSuffix(r.Name, "-fm"),
		})

		if !isJsonOutput {
			if err := table.Append(row); err != nil {
				return fmt.Errorf("append route row: %w", err)
			}
		}
	}

	if isJsonOutput {
		return json.NewEncoder(os.Stdout).Encode(jsonOutput)
	}
	return table.Render()
}
