{{ .Copyright }}

// ./{{ .PkgName }} gopher helloworld

package gopher

import (
	"errors"
	"fmt"

	"github.com/retail-ai-inc/bean/v3/trace"
	"github.com/spf13/cobra"
)

func init() {
	cmd := &cobra.Command{
		Use:   "helloworld",
		Short: "Hello world!",
		Long:  `This command will just print hello world otherwise hello mars`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := NewHellowWorld(); err != nil {
				return err
			}
			err := helloWorld("hello")
			if err != nil {
				// If you turn on `sentry` via env.json then the error will be captured by sentry otherwise ignore.
				trace.SentryCaptureException(cmd.Context(), err)
			}

			return err
		},
	}

	GopherCmd.AddCommand(cmd)
}

func NewHellowWorld() error {
	// IMPORTANT: If you pass `false` then database connection will not be initialized.
	_, err := initBean(false)
	return err
}

func helloWorld(h string) error {
	if h == "hello" {
		fmt.Println("hellow world")
		return nil
	}

	return errors.New("hello mars")
}
