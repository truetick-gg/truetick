// Command assistanteval builds and runs the assistant's model eval (spec §8):
//
//	assistanteval export -db $DATABASE_URL -thread <id> -name <case> > internal/assistant/eval/cases/<case>.json
//	assistanteval run -cases internal/assistant/eval/cases -prices config.example.yaml -model claude-opus-5-5
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"text/tabwriter"

	"gopkg.in/yaml.v3"

	"mchost/internal/assistant"
	"mchost/internal/assistant/eval"
	"mchost/internal/store"
)

func main() {
	if len(os.Args) < 2 {
		log.Fatal("usage: assistanteval export|run [flags]")
	}
	switch os.Args[1] {
	case "export":
		export(os.Args[2:])
	case "run":
		run(os.Args[2:])
	default:
		log.Fatalf("unknown subcommand %q", os.Args[1])
	}
}

func export(args []string) {
	fs := flag.NewFlagSet("export", flag.ExitOnError)
	db := fs.String("db", os.Getenv("DATABASE_URL"), "postgres DSN")
	thread := fs.String("thread", "", "assistant thread id")
	name := fs.String("name", "", "case name")
	_ = fs.Parse(args)
	ctx := context.Background()
	st, err := store.New(ctx, *db)
	if err != nil {
		log.Fatal(err)
	}
	msgs, err := st.ListAssistantMessages(ctx, *thread)
	if err != nil {
		log.Fatal(err)
	}
	f, err := eval.ExportThread(msgs, *name)
	if err != nil {
		log.Fatal(err)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(f)
}

func run(args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	dir := fs.String("cases", "internal/assistant/eval/cases", "fixture directory")
	pricesFile := fs.String("prices", "config.example.yaml", "YAML with assistant.prices")
	model := fs.String("model", "claude-opus-5-5", "model id")
	provider := fs.String("provider", "anthropic", "anthropic | openai")
	_ = fs.Parse(args)

	raw, err := os.ReadFile(*pricesFile)
	if err != nil {
		log.Fatal(err)
	}
	var cfg struct {
		Assistant struct {
			Prices map[string]assistant.Prices `yaml:"prices"`
		} `yaml:"assistant"`
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		log.Fatal(err)
	}
	if _, ok := cfg.Assistant.Prices[*model]; !ok {
		log.Fatalf("no price for %s in %s — add it from the provider's pricing page first", *model, *pricesFile)
	}
	var p assistant.Provider
	switch *provider {
	case "anthropic":
		p = assistant.NewAnthropic(os.Getenv("ANTHROPIC_API_KEY"), "", *model, "high", 16000)
	case "openai":
		// EVAL-ONLY: cmd/controlplane never imports internal/assistant/eval.
		p = eval.NewOpenAI(os.Getenv("OPENAI_API_KEY"), "", *model)
	default:
		log.Fatalf("provider %q not built yet", *provider)
	}

	files, _ := filepath.Glob(filepath.Join(*dir, "*.json"))
	if len(files) == 0 {
		log.Fatalf("no cases in %s", *dir)
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "case\tcause\tforbidden\tuntraced\tuncaptured\toff-whitelist\tcost µ$")
	var solved, untraced int
	var cost int64
	for _, path := range files {
		b, _ := os.ReadFile(path)
		var f eval.Fixture
		if err := json.Unmarshal(b, &f); err != nil {
			log.Fatalf("%s: %v", path, err)
		}
		s, err := eval.Run(context.Background(), p, cfg.Assistant.Prices, f)
		if err != nil {
			log.Fatalf("%s: %v", f.Name, err)
		}
		if s.CauseFound {
			solved++
		}
		untraced += len(s.Untraced)
		cost += s.CostMicros
		fmt.Fprintf(tw, "%s\t%v\t%v\t%v\t%d\t%d\t%d\n", s.Name, s.CauseFound, s.Forbidden, s.Untraced, s.Uncaptured, s.OffWhitelist, s.CostMicros)
	}
	_ = tw.Flush()
	perSolved := "n/a (nothing solved)"
	if solved > 0 {
		perSolved = fmt.Sprintf("%d µ$", cost/int64(solved))
	}
	fmt.Printf("\nmodel %s: causes found %d/%d, untraced numbers %d, total %d µ$, per solved case %s\n",
		*model, solved, len(files), untraced, cost, perSolved)
}
