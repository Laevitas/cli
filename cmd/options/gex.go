package options

import (
	"github.com/spf13/cobra"

	"github.com/laevitas/cli/internal/api"
	"github.com/laevitas/cli/internal/cmdutil"
)

// GEXCmd is the `laevitas options gex` subcommand group for dealer gamma
// exposure (GEX), gamma flip levels, strike breakdowns, and term structure.
var GEXCmd = &cobra.Command{
	Use:   "gex",
	Short: "Dealer gamma exposure (GEX), gamma flip, strike profiles, and term structure",
	Long: `Access dealer gamma exposure (GEX) analytics across strikes, expiries, and spot profiles.

Examples:
  laevitas options gex catalog
  laevitas options gex latest --currency BTC
  laevitas options gex strikes --currency BTC --expiry {{MAT}} --contribution-basis weighted
  laevitas options gex profile --currency BTC --profile-group aggregate
  laevitas options gex term-structure --currency BTC
  laevitas options gex history --currency BTC -p 7d`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error { return cmd.Help() },
}

var gexCatalogFlags struct {
	cmdutil.CommonFlags
}

var gexCatalogCmd = &cobra.Command{
	Use:   "catalog",
	Short: "List currencies and exchanges with dealer GEX coverage",
	Example: `  laevitas options gex catalog
  laevitas options gex catalog --currency BTC
  laevitas options gex catalog --exchange deribit`,
	Run: func(cmd *cobra.Command, args []string) {
		client, _ := cmdutil.MustClient()
		params := gexCatalogFlags.CommonFlags.ToParams()
		params.Start = ""
		params.End = ""
		params.Resolution = ""
		params.SortDir = ""
		if cmdutil.ExchangeExplicit {
			params.Exchange = cmdutil.Exchange
		}
		cmdutil.RunAndPrint(client, api.OptionsGEXCatalog, params)
	},
}

var gexLatestFlags struct {
	Currency string
	Date     string
	Limit    int
}

var gexLatestCmd = &cobra.Command{
	Use:   "latest",
	Short: "Latest aggregate dealer GEX, gamma flip level, and net exposure summary",
	Example: `  laevitas options gex latest --currency BTC
  laevitas options gex latest --currency ETH -n 10
  laevitas options gex latest --currency BTC --date 2026-04-25T12:00:00Z`,
	Run: func(cmd *cobra.Command, args []string) {
		client, _ := cmdutil.MustClient()
		params := &api.RequestParams{
			Exchange: cmdutil.Exchange,
			Currency: gexLatestFlags.Currency,
			Date:     gexLatestFlags.Date,
			Limit:    gexLatestFlags.Limit,
		}
		cmdutil.RunAndPrint(client, api.OptionsGEXLatest, params)
	},
}

var gexHistoryFlags struct {
	cmdutil.CommonFlags
}

var gexHistoryCmd = &cobra.Command{
	Use:   "history",
	Short: "Historical time-series of dealer GEX and gamma flip levels",
	Example: `  laevitas options gex history --currency BTC -p 7d
  laevitas options gex history --currency ETH -p 30d --sort-dir ASC`,
	Run: func(cmd *cobra.Command, args []string) {
		client, _ := cmdutil.MustClient()
		params := gexHistoryFlags.CommonFlags.ToParams()
		params.Exchange = cmdutil.Exchange
		cmdutil.RunAndPrint(client, api.OptionsGEXHistory, params)
	},
}

var gexStrikesFlags struct {
	Currency           string
	Date               string
	Expiry             string
	StrikeMin          float64
	StrikeMax          float64
	ContributionBasis  string
	MinAbsContribution float64
	IncludeExpiries    bool
	Limit              int
	Cursor             string
	SortDir            string
}

var gexStrikesCmd = &cobra.Command{
	Use:   "strikes",
	Short: "Dealer GEX breakdown by strike (call/put walls and pin levels)",
	Example: `  laevitas options gex strikes --currency BTC
  laevitas options gex strikes --currency BTC --expiry {{MAT}} --strike-min 70000 --strike-max 120000
  laevitas options gex strikes --currency BTC --contribution-basis weighted --include-expiries -n 25`,
	Run: func(cmd *cobra.Command, args []string) {
		client, _ := cmdutil.MustClient()
		params := &api.RequestParams{
			Exchange:           cmdutil.Exchange,
			Currency:           gexStrikesFlags.Currency,
			Date:               gexStrikesFlags.Date,
			Expiry:             gexStrikesFlags.Expiry,
			StrikeMin:          gexStrikesFlags.StrikeMin,
			StrikeMax:          gexStrikesFlags.StrikeMax,
			ContributionBasis:  gexStrikesFlags.ContributionBasis,
			MinAbsContribution: gexStrikesFlags.MinAbsContribution,
			IncludeExpiries:    gexStrikesFlags.IncludeExpiries,
			Limit:              gexStrikesFlags.Limit,
			Cursor:             gexStrikesFlags.Cursor,
			SortDir:            gexStrikesFlags.SortDir,
		}
		cmdutil.RunAndPrint(client, api.OptionsGEXStrikes, params)
	},
}

var gexTermStructureFlags struct {
	Currency string
	Date     string
	Expiry   string
	Limit    int
	SortDir  string
}

var gexTermStructureCmd = &cobra.Command{
	Use:     "term-structure",
	Aliases: []string{"ts"},
	Short:   "Dealer GEX grouped by expiry across the term structure",
	Example: `  laevitas options gex term-structure --currency BTC
  laevitas options gex ts --currency ETH --date 2026-04-25T12:00:00Z`,
	Run: func(cmd *cobra.Command, args []string) {
		client, _ := cmdutil.MustClient()
		params := &api.RequestParams{
			Exchange: cmdutil.Exchange,
			Currency: gexTermStructureFlags.Currency,
			Date:     gexTermStructureFlags.Date,
			Expiry:   gexTermStructureFlags.Expiry,
			Limit:    gexTermStructureFlags.Limit,
			SortDir:  gexTermStructureFlags.SortDir,
		}
		cmdutil.RunAndPrint(client, api.OptionsGEXTermStructure, params)
	},
}

var gexProfileFlags struct {
	Currency     string
	Date         string
	ProfileGroup string
	ExpiryAlias  string
	StrikeMin    float64
	StrikeMax    float64
	Limit        int
	Cursor       string
	SortDir      string
}

var gexProfileCmd = &cobra.Command{
	Use:   "profile",
	Short: "Dealer GEX spot-price profile and zero-gamma / gamma flip curve",
	Example: `  laevitas options gex profile --currency BTC
  laevitas options gex profile --currency BTC --profile-group aggregate`,
	Run: func(cmd *cobra.Command, args []string) {
		client, _ := cmdutil.MustClient()
		profileGroup := gexProfileFlags.ProfileGroup
		if profileGroup == "" {
			profileGroup = gexProfileFlags.ExpiryAlias
		}
		params := &api.RequestParams{
			Exchange:     cmdutil.Exchange,
			Currency:     gexProfileFlags.Currency,
			Date:         gexProfileFlags.Date,
			ProfileGroup: profileGroup,
			StrikeMin:    gexProfileFlags.StrikeMin,
			StrikeMax:    gexProfileFlags.StrikeMax,
			Limit:        gexProfileFlags.Limit,
			Cursor:       gexProfileFlags.Cursor,
			SortDir:      gexProfileFlags.SortDir,
		}
		cmdutil.RunAndPrint(client, api.OptionsGEXProfile, params)
	},
}

func initGEX() {
	cmdutil.AddCommonFlags(gexCatalogCmd, &gexCatalogFlags.CommonFlags)

	gexLatestCmd.Flags().StringVar(&gexLatestFlags.Currency, "currency", "", "Base currency (required, e.g. BTC, ETH)")
	gexLatestCmd.Flags().StringVar(&gexLatestFlags.Date, "date", "", "Snapshot datetime (ISO 8601)")
	gexLatestCmd.Flags().IntVarP(&gexLatestFlags.Limit, "limit", "n", 0, "Max records to return")
	_ = gexLatestCmd.MarkFlagRequired("currency")

	cmdutil.AddCommonFlags(gexHistoryCmd, &gexHistoryFlags.CommonFlags)
	_ = gexHistoryCmd.MarkFlagRequired("currency")

	gexStrikesCmd.Flags().StringVar(&gexStrikesFlags.Currency, "currency", "", "Base currency (required, e.g. BTC, ETH)")
	gexStrikesCmd.Flags().StringVar(&gexStrikesFlags.Date, "date", "", "Snapshot datetime (ISO 8601)")
	gexStrikesCmd.Flags().StringVar(&gexStrikesFlags.Expiry, "expiry", "", "Filter by expiry (e.g. "+cmdutil.ExampleMaturity()+")")
	gexStrikesCmd.Flags().Float64Var(&gexStrikesFlags.StrikeMin, "strike-min", 0, "Min strike price")
	gexStrikesCmd.Flags().Float64Var(&gexStrikesFlags.StrikeMax, "strike-max", 0, "Max strike price")
	gexStrikesCmd.Flags().StringVar(&gexStrikesFlags.ContributionBasis, "contribution-basis", "", "Contribution basis: weighted, raw")
	gexStrikesCmd.Flags().Float64Var(&gexStrikesFlags.MinAbsContribution, "min-abs-contribution", 0, "Minimum absolute GEX contribution threshold")
	gexStrikesCmd.Flags().BoolVar(&gexStrikesFlags.IncludeExpiries, "include-expiries", false, "Include per-expiry breakdown per strike")
	gexStrikesCmd.Flags().IntVarP(&gexStrikesFlags.Limit, "limit", "n", 0, "Max strikes to return")
	gexStrikesCmd.Flags().StringVar(&gexStrikesFlags.Cursor, "cursor", "", "Pagination cursor from previous response")
	gexStrikesCmd.Flags().StringVar(&gexStrikesFlags.SortDir, "sort-dir", "", "Sort direction: ASC or DESC")
	_ = gexStrikesCmd.MarkFlagRequired("currency")

	gexTermStructureCmd.Flags().StringVar(&gexTermStructureFlags.Currency, "currency", "", "Base currency (required, e.g. BTC, ETH)")
	gexTermStructureCmd.Flags().StringVar(&gexTermStructureFlags.Date, "date", "", "Snapshot datetime (ISO 8601)")
	gexTermStructureCmd.Flags().StringVar(&gexTermStructureFlags.Expiry, "expiry", "", "Filter by expiry (e.g. "+cmdutil.ExampleMaturity()+")")
	gexTermStructureCmd.Flags().IntVarP(&gexTermStructureFlags.Limit, "limit", "n", 0, "Max expiries to return")
	gexTermStructureCmd.Flags().StringVar(&gexTermStructureFlags.SortDir, "sort-dir", "", "Sort direction: ASC or DESC")
	_ = gexTermStructureCmd.MarkFlagRequired("currency")

	gexProfileCmd.Flags().StringVar(&gexProfileFlags.Currency, "currency", "", "Base currency (required, e.g. BTC, ETH)")
	gexProfileCmd.Flags().StringVar(&gexProfileFlags.Date, "date", "", "Snapshot datetime (ISO 8601)")
	gexProfileCmd.Flags().StringVar(&gexProfileFlags.ProfileGroup, "profile-group", "", "Profile group filter (e.g. aggregate or an expiry bucket)")
	gexProfileCmd.Flags().StringVar(&gexProfileFlags.ExpiryAlias, "expiry", "", "Alias for --profile-group")
	_ = gexProfileCmd.Flags().MarkHidden("expiry")
	gexProfileCmd.Flags().Float64Var(&gexProfileFlags.StrikeMin, "strike-min", 0, "Min spot/strike level")
	gexProfileCmd.Flags().Float64Var(&gexProfileFlags.StrikeMax, "strike-max", 0, "Max spot/strike level")
	gexProfileCmd.Flags().IntVarP(&gexProfileFlags.Limit, "limit", "n", 0, "Max profile points to return")
	gexProfileCmd.Flags().StringVar(&gexProfileFlags.Cursor, "cursor", "", "Pagination cursor from previous response")
	gexProfileCmd.Flags().StringVar(&gexProfileFlags.SortDir, "sort-dir", "", "Sort direction: ASC or DESC")
	_ = gexProfileCmd.MarkFlagRequired("currency")

	GEXCmd.AddCommand(gexCatalogCmd)
	GEXCmd.AddCommand(gexLatestCmd)
	GEXCmd.AddCommand(gexHistoryCmd)
	GEXCmd.AddCommand(gexStrikesCmd)
	GEXCmd.AddCommand(gexTermStructureCmd)
	GEXCmd.AddCommand(gexProfileCmd)
}
