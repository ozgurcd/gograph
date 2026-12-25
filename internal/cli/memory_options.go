package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/ozgurcd/gograph/internal/memorylimit"
)

// optimizeEnv selects what every command of the process spends least of, as
// the --optimize flag does for one command.
const optimizeEnv = "GOGRAPH_OPTIMIZE"

// processMode is the mode of commands without a --memory-mode of their own.
var processMode = memorylimit.ModeStandard

func defaultMemoryPolicy() memorylimit.Policy { return memorylimit.Policy{Mode: processMode} }

// optimizeMode returns the mode that the flag's value, or without one the
// environment, selects.
func optimizeMode(flag string) (memorylimit.Mode, error) {
	name, value := "--optimize", flag
	if value == "" {
		name, value = optimizeEnv, os.Getenv(optimizeEnv)
	}
	if strings.TrimSpace(value) == "" {
		return memorylimit.ModeStandard, nil
	}
	mode, err := memorylimit.ParseMode(value)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return mode, nil
}

func parseMemoryOption(args []string, index int, policy *memorylimit.Policy) (bool, int, error) {
	argument := args[index]
	switch {
	case argument == "--memory-mode":
		if index+1 >= len(args) {
			return true, index, fmt.Errorf("--memory-mode requires speed, balanced or memory")
		}
		mode, err := memorylimit.ParseMode(args[index+1])
		if err != nil {
			return true, index, fmt.Errorf("--memory-mode: %w", err)
		}
		policy.Mode = mode
		return true, index + 1, nil
	case strings.HasPrefix(argument, "--memory-mode="):
		mode, err := memorylimit.ParseMode(strings.TrimPrefix(argument, "--memory-mode="))
		if err != nil {
			return true, index, fmt.Errorf("--memory-mode: %w", err)
		}
		policy.Mode = mode
		return true, index, nil
	case argument == "--max-memory":
		if index+1 >= len(args) {
			return true, index, fmt.Errorf("--max-memory requires a size such as 1GiB")
		}
		bytes, err := memorylimit.ParseSize(args[index+1])
		if err != nil {
			return true, index, fmt.Errorf("invalid --max-memory: %w", err)
		}
		policy.MaxBytes = bytes
		return true, index + 1, nil
	case strings.HasPrefix(argument, "--max-memory="):
		bytes, err := memorylimit.ParseSize(strings.TrimPrefix(argument, "--max-memory="))
		if err != nil {
			return true, index, fmt.Errorf("invalid --max-memory: %w", err)
		}
		policy.MaxBytes = bytes
		return true, index, nil
	default:
		return false, index, nil
	}
}

func memoryPolicySummary(policy memorylimit.Policy) string {
	switch policy.Mode {
	case memorylimit.ModeSpeed:
		return "speed"
	case memorylimit.ModeStandard:
		return "standard"
	}
	if policy.MaxBytes == 0 {
		return "low (aggressive reclamation; existing Go runtime limit preserved)"
	}
	return fmt.Sprintf("low (soft Go runtime memory target %s; not an RSS or hard limit)", memorylimit.FormatSize(policy.MaxBytes))
}
