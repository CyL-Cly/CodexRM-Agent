package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/CyL-Cly/CodexRM-Agent/internal/agentcontrol"
	"github.com/skip2/go-qrcode"
)

const cliUsage = `Agent CLI (requires a running Agent under the same user):
  codexrm-agent config set-endpoint [--config PATH] [--enrollment-key-stdin] URL
  codexrm-agent config set-settings-password [--config PATH] --stdin
  codexrm-agent pair [--config PATH] [--json]
`

func isCLICommand(name string) bool {
	return name == "config" || name == "pair" || name == "help"
}

func runCLI(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) error {
	if args[0] == "help" || len(args) == 1 && args[0] == "config" || len(args) == 2 && args[0] == "config" && (args[1] == "-h" || args[1] == "--help") {
		_, err := io.WriteString(out, cliUsage)
		return err
	}
	command, remaining := args[0], args[1:]
	if command == "config" {
		command, remaining = remaining[0], remaining[1:]
		if command != "set-endpoint" && command != "set-settings-password" {
			return errors.New("未知的配置命令；请运行 codexrm-agent help")
		}
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = io.WriteString(stderr, cliUsage) }
	config := flags.String("config", defaultConfigPath(), "the running Agent's connection settings JSON")
	var fromStdin, asJSON bool
	switch command {
	case "set-endpoint":
		flags.BoolVar(&fromStdin, "enrollment-key-stdin", false, "read the enrollment key from stdin")
	case "set-settings-password":
		flags.BoolVar(&fromStdin, "stdin", false, "read the password from stdin")
	case "pair":
		flags.BoolVar(&asJSON, "json", false, "print machine-readable pairing details")
	}
	if err := flags.Parse(remaining); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	switch command {
	case "set-endpoint":
		if flags.NArg() != 1 {
			return errors.New("用法: codexrm-agent config set-endpoint [选项] URL")
		}
		input := agentcontrol.Endpoint{Server: flags.Arg(0)}
		if fromStdin {
			line, err := readSecretLine(in, 4096)
			if err != nil {
				return err
			}
			input.EnrollmentKey = &line
		}
		var result agentcontrol.Endpoint
		if err := agentcontrol.Call(ctx, *config, agentcontrol.EndpointPath, input, &result); err != nil {
			return err
		}
		_, err := fmt.Fprintf(out, "Remote endpoint saved: %s\nAgent is reconnecting.\n", result.Server)
		return err
	case "set-settings-password":
		if flags.NArg() != 0 || !fromStdin {
			return errors.New("请通过标准输入提供密码: codexrm-agent config set-settings-password --stdin")
		}
		password, err := readSecretLine(in, 128)
		if err != nil {
			return err
		}
		var result agentcontrol.Settings
		if err := agentcontrol.Call(ctx, *config, agentcontrol.PasswordPath, agentcontrol.Password{Password: password}, &result); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "Settings password updated: %s\n", result.URL)
		return err
	case "pair":
		if flags.NArg() != 0 {
			return errors.New("用法: codexrm-agent pair [--config PATH] [--json]")
		}
		var pair agentcontrol.Pairing
		if err := agentcontrol.Call(ctx, *config, agentcontrol.PairPath, struct{}{}, &pair); err != nil {
			return err
		}
		if asJSON {
			return json.NewEncoder(out).Encode(pair)
		}
		qr, err := qrcode.New(pair.Link, qrcode.Medium)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "Pairing code: %s\nPairing link: %s\nExpires at: %s\nScan with the CodexRM app:\n%s",
			pair.Code, pair.Link, time.Unix(pair.ExpiresAt, 0).Local().Format(time.RFC3339), qr.ToSmallString(false))
		return err
	}
	return errors.New("unknown Agent CLI command")
}

func readSecretLine(in io.Reader, max int) (string, error) {
	line, err := bufio.NewReader(io.LimitReader(in, int64(max)+3)).ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || len(line) == 0) {
		return "", errors.New("未能从标准输入读取凭据")
	}
	line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
	if len(line) > max {
		return "", errors.New("标准输入的凭据过长")
	}
	return line, nil
}
