package cli

import (
	"fmt"
	"io"
	"net"
	"net/http"

	"github.com/spf13/cobra"
)

var Version = "development"

func Execute() error { return NewRootCmd().Execute() }
func NewRootCmd() *cobra.Command {
	var config string
	cmd := &cobra.Command{Use: "filegate", Short: "Single-directory Linux file gateway", SilenceUsage: true, SilenceErrors: true}
	cmd.CompletionOptions.DisableDefaultCmd = true
	cmd.PersistentFlags().StringVar(&config, "config", "/etc/filegate/conf.yaml", "Static YAML configuration")
	cmd.AddCommand(&cobra.Command{Use: "serve", Short: "Serve the configured directory over HTTP", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		c, e := LoadConfig(config)
		if e != nil {
			return e
		}
		return serve(cmd.Context(), c)
	}})
	cmd.AddCommand(&cobra.Command{Use: "validate", Short: "Check the configuration, paths and token", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		c, e := LoadConfig(config)
		if e == nil {
			_, e = c.token()
		}
		if e == nil {
			fmt.Fprintln(cmd.OutOrStdout(), "Configuration valid")
		}
		return e
	}})
	cmd.AddCommand(&cobra.Command{Use: "status", Short: "Show daemon version and enabled features", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		c, e := LoadConfig(config)
		if e != nil {
			return e
		}
		token, e := c.token()
		if e != nil {
			return e
		}
		host, port, _ := net.SplitHostPort(c.Server.Listen)
		if host == "" || host == "0.0.0.0" {
			host = "127.0.0.1"
		} else if host == "::" {
			host = "::1"
		}
		u := "http://" + net.JoinHostPort(host, port) + "/v1/system"
		req, e := http.NewRequestWithContext(cmd.Context(), "GET", u, nil)
		if e != nil {
			return e
		}
		req.Header.Set("Authorization", "Bearer "+token)
		client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: c.Server.HeaderTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, e := client.Do(req)
		if e != nil {
			return e
		}
		defer resp.Body.Close()
		_, e = io.Copy(cmd.OutOrStdout(), resp.Body)
		if e == nil && resp.StatusCode >= 300 {
			e = fmt.Errorf("daemon returned %s", resp.Status)
		}
		return e
	}})
	cmd.AddCommand(&cobra.Command{Use: "version", Short: "Print the local build version", Args: cobra.NoArgs, Run: func(cmd *cobra.Command, _ []string) { fmt.Fprintln(cmd.OutOrStdout(), Version) }})
	return cmd
}
