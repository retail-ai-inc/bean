{{ .Copyright }}
package gopher

import (
	"fmt"
	"sync"

	// msentry "{{ .PkgPath }}/packages/sentry"
	// "{{ .PkgPath }}/repositories"
	// "{{ .PkgPath }}/services"

	"github.com/getsentry/sentry-go"
	"github.com/retail-ai-inc/bean/v3"
	"github.com/retail-ai-inc/bean/v3/config"
	"github.com/retail-ai-inc/bean/v3/helpers"
	"github.com/spf13/cobra"
)

var GopherCmd = &cobra.Command{
	Use:   "gopher [command]",
	Short: "This command requires a sub command parameter of your own.",
	Long:  "This command requires a sub command parameter. You can create a new sub command by creating a new go file under `gopher` directory. An example can be found here: https://github.com/retail-ai-inc/bean/v3#make-your-own-commands",
}

var b *bean.Bean
var once sync.Once
var initErr error

func initBean(isInitDB ...bool) (*bean.Bean, error) {
	once.Do(func() {
		if config.Bean == nil {
			initErr = bean.ErrConfigNotLoaded
			return
		}
		// Prepare sentry options before initialize bean.
		if config.Bean.Sentry.On {
			config.Bean.Sentry.ClientOptions = &sentry.ClientOptions{
				Debug:       config.Bean.Sentry.Debug,
				Dsn:         config.Bean.Sentry.Dsn,
				Environment: config.Bean.Environment,
				//BeforeSend:       msentry.CustomBeforeSend, // Default beforeSend function. You can initialize your own custom function.
				AttachStacktrace: true,
				TracesSampleRate: helpers.FloatInRange(config.Bean.Sentry.TracesSampleRate, 0.0, 1.0),
			}
		}

		// Create a bean object
		var err error
		b, err = bean.New()
		if err != nil {
			initErr = fmt.Errorf("initialize bean: %w", err)
			return
		}
		b.Echo.AcquireContext().Reset(nil, nil)

		// IMPORTANT - This is very useful when you run some cloudfunction/command in GCP/AWS/Azure and you cannot connect
		// your memorystore/SQL/mongo server from cloudfunction/VM using usual `host` ip. Therfore, you can set
		// a different host ip by setting a different host parameter inside your `TenantConnections` table under
		// `Connections` JSON.
		bean.TenantAlterDbHostParam = ""

		// Init DB dependency.
		if len(isInitDB) == 0 || isInitDB[0] {
			if err := b.InitDB(); err != nil {
				initErr = fmt.Errorf("initialize databases: %w", err)
			}
		}
	})

	return b, initErr
}

func Shutdown() error {
	if b == nil {
		return nil
	}
	return b.ShutdownAll()
}
