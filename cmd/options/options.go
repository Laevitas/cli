package options

import (
	"github.com/spf13/cobra"

	"github.com/laevitas/cli/internal/api"
	"github.com/laevitas/cli/internal/cmdutil"
)

var Cmd = &cobra.Command{
	Use:   "options",
	Short: "Options data — flow, trades, volatility, Greeks, OI, vol-surface",
	Long: `Access options data from Deribit and Binance.

Examples:
  laevitas options catalog
  laevitas options snapshot --currency BTC
  laevitas options flow --currency BTC --min-premium 5000
  laevitas options trades --currency ETH --direction buy --block-only
  laevitas options volatility {{OPT_C}} -p 24h
  laevitas options ohlcvt {{OPT_C}} -p 3d -r 1h
  laevitas options vol-surface snapshot --currency BTC`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error { return cmd.Help() },
}

var catalogFlags struct {
	cmdutil.CommonFlags
	Maturity   string
	OptionType string
	StrikeMin  float64
	StrikeMax  float64
}

var catalogCmd = &cobra.Command{
	Use:   "catalog",
	Short: "List options instruments (paginated)",
	Example: `  laevitas options catalog
  laevitas options catalog --exchange binance
  laevitas options catalog --currency BTC --maturity {{MAT}} --option-type C
  laevitas options catalog --currency BTC --strike-min 80000 --strike-max 120000`,
	Run: func(cmd *cobra.Command, args []string) {
		client, _ := cmdutil.MustClient()
		params := catalogFlags.CommonFlags.ToParams()
		params.Start = ""
		params.End = ""
		params.Resolution = ""
		params.SortDir = ""
		// Cross-exchange registry — only filter by exchange when the
		// user explicitly asked for one. See cmdutil.ExchangeExplicit.
		if cmdutil.ExchangeExplicit {
			params.Exchange = cmdutil.Exchange
		}
		params.Maturity = catalogFlags.Maturity
		params.OptionType = catalogFlags.OptionType
		params.StrikeMin = catalogFlags.StrikeMin
		params.StrikeMax = catalogFlags.StrikeMax
		cmdutil.RunAndPrint(client, api.OptionsCatalog, params)
	},
}

var snapshotFlags struct {
	Currency       string
	InstrumentName string
	Date           string
}

var snapshotCmd = &cobra.Command{
	Use:   "snapshot",
	Short: "Options chain or single-instrument snapshot — mark, IV, Greeks, OI",
	Example: `  laevitas options snapshot --currency BTC
  laevitas options snapshot --instrument {{OPT_C}}
  laevitas options snapshot --currency ETH --date 2025-02-01T12:00:00Z`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if snapshotFlags.Currency == "" && snapshotFlags.InstrumentName == "" {
			return &cmdutil.CLIError{
				CodeStr:    cmdutil.ErrCodeInvalidArgs,
				Message:    "options snapshot requires either --currency or --instrument",
				Suggestion: "laevitas options snapshot --currency BTC   OR   laevitas options snapshot --instrument " + cmdutil.ExampleOptionInstrument("BTC", 100000, "C"),
			}
		}
		client, _ := cmdutil.MustClient()
		params := &api.RequestParams{
			Exchange:       cmdutil.Exchange,
			Currency:       snapshotFlags.Currency,
			InstrumentName: snapshotFlags.InstrumentName,
			Date:           snapshotFlags.Date,
		}
		cmdutil.RunAndPrint(client, api.OptionsSnapshot, params)
		return nil
	},
}

var flowFlags struct {
	Currency   string
	Start      string
	End        string
	MinPremium float64
	TopN       int
}

var flowCmd = &cobra.Command{
	Use:   "flow",
	Short: "Aggregated options flow summary — premium, Greeks, notable trades",
	Long: `Returns a complete options flow summary including premium-weighted
volume, Greeks exposure, notable trades, and most active strikes — all
in a single call.

Flag notes:
  --currency is required.
  --top-n caps the notable-trades / active-strikes lists. NOT a
    pagination flag — flow returns a single aggregated record per
    request, so -n / --limit / --cursor do not apply.
  --min-premium filters notable trades to those above the threshold (USD).`,
	Example: `  laevitas options flow --currency BTC
  laevitas options flow --currency BTC --min-premium 10000 --top-n 20`,
	Run: func(cmd *cobra.Command, args []string) {
		client, _ := cmdutil.MustClient()
		params := &api.RequestParams{
			Exchange:   cmdutil.Exchange,
			Currency:   flowFlags.Currency,
			Start:      flowFlags.Start,
			End:        flowFlags.End,
			MinPremium: flowFlags.MinPremium,
			Extra:      map[string]string{},
		}
		if flowFlags.TopN > 0 {
			params.Extra["top_n"] = cmdutil.Itoa(flowFlags.TopN)
		}
		cmdutil.RunAndPrint(client, api.OptionsFlow, params)
	},
}

var tradesFlags struct {
	cmdutil.CommonFlags
	InstrumentName string
	BlockTradeID   string
	Direction      string
	OptionType     string
	Maturity       string
	MinPremium     float64
	MinNotional    float64
	Sort           string
	BlockOnly      bool
	OpeningOnly    bool
	TopN           int
}

var tradesCmd = &cobra.Command{
	Use:   "trades",
	Short: "Individual options trades with full Greeks and details",
	Long: `Fetch options trades. Provide --instrument for a specific option,
--block-trade-id for all legs of a block trade, or --currency for
cross-instrument flow (max 30-day window).`,
	Example: `  laevitas options trades --currency BTC --min-premium 5000
  laevitas options trades --instrument {{OPT_C}}
  laevitas options trades --currency ETH --direction buy --block-only --sort notional --top-n 10 -p 30d
  laevitas options trades --currency BTC --block-trade-id <block_trade_id>`,
	Run: func(cmd *cobra.Command, args []string) {
		client, _ := cmdutil.MustClient()
		params := tradesFlags.CommonFlags.ToParams()
		// When looking up a specific block_trade_id without explicit time flags,
		// omit Start/End so API v2's 30-day default lookback applies instead of
		// the CLI's 7-day default window.
		if tradesFlags.BlockTradeID != "" && tradesFlags.Period == "" && tradesFlags.Start == "" && tradesFlags.End == "" {
			params.Start = ""
			params.End = ""
		}
		params.InstrumentName = tradesFlags.InstrumentName
		params.BlockTradeID = tradesFlags.BlockTradeID
		params.Direction = tradesFlags.Direction
		params.OptionType = tradesFlags.OptionType
		params.Maturity = tradesFlags.Maturity
		params.MinPremium = tradesFlags.MinPremium
		params.MinNotional = tradesFlags.MinNotional
		params.Sort = tradesFlags.Sort
		params.BlockOnly = tradesFlags.BlockOnly
		params.OpeningOnly = tradesFlags.OpeningOnly
		params.TopN = tradesFlags.TopN
		cmdutil.RunAndPrint(client, api.OptionsTrades, params)
	},
}

// ─── trades-summary ─────────────────────────────────────────────────────────

var tradesSummaryFlags struct {
	cmdutil.CommonFlags
	GroupBy     string
	SortBy      string
	Direction   string
	BlockOnly   bool
	OpeningOnly bool
	OptionType  string
	Maturity    string
	MinPremium  float64
	MinNotional float64
	Strategy    string
}

var tradesSummaryCmd = &cobra.Command{
	Use:     "trades-summary",
	Aliases: []string{"ts"},
	Short:   "Aggregated options trade statistics grouped by axis",
	Long: `Returns aggregated options trade statistics grouped by a chosen axis.
Valid --group-by values: exchange, instrument_name, strike, maturity, option_type, direction, strategy, block_trade_id.

Flag notes:
  --group-by is required (the API needs to know what axis to aggregate on).
  --sort-by orders buckets by volume, notional, or premium_usd.
  Standard -n / --limit / pagination flags apply to the row count returned;
    each row represents one bucket of the chosen group.`,
	Example: `  laevitas options trades-summary --currency BTC --group-by maturity
  laevitas options trades-summary --currency BTC --group-by option_type --min-premium 5000
  laevitas options trades-summary --currency BTC --group-by block_trade_id --block-only --sort-by notional -p 7d -n 10
  laevitas options ts --currency ETH --group-by strike -p 24h`,
	Run: func(cmd *cobra.Command, args []string) {
		client, _ := cmdutil.MustClient()
		params := tradesSummaryFlags.CommonFlags.ToParams()
		params.Exchange = cmdutil.Exchange
		params.GroupBy = tradesSummaryFlags.GroupBy
		params.SortBy = tradesSummaryFlags.SortBy
		params.Direction = tradesSummaryFlags.Direction
		params.BlockOnly = tradesSummaryFlags.BlockOnly
		params.OpeningOnly = tradesSummaryFlags.OpeningOnly
		params.OptionType = tradesSummaryFlags.OptionType
		params.Maturity = tradesSummaryFlags.Maturity
		params.MinPremium = tradesSummaryFlags.MinPremium
		params.MinNotional = tradesSummaryFlags.MinNotional
		params.Strategy = tradesSummaryFlags.Strategy
		cmdutil.RunAndPrint(client, api.OptionsTradesSummary, params)
	},
}

// ─── ohlcvt ─────────────────────────────────────────────────────────────────

var ohlcvFlags cmdutil.CommonFlags

var ohlcvCmd = &cobra.Command{
	Use:     "ohlcvt <instrument>",
	Aliases: []string{"ohlcv"},
	Short:   "OHLCVT candle data for a specific option",
	Args:    cobra.ExactArgs(1),
	Example: `  laevitas options ohlcvt {{OPT_C}} -p 24h
  laevitas options ohlcvt {{OPT_C}} -p 3d -r 1h`,
	Run: func(cmd *cobra.Command, args []string) {
		client, _ := cmdutil.MustClient()
		params := ohlcvFlags.ToParams()
		params.InstrumentName = args[0]
		cmdutil.RunAndPrint(client, api.OptionsOHLCVT, params)
	},
}

var oiFlags cmdutil.CommonFlags

var oiCmd = &cobra.Command{
	Use:     "oi <instrument>",
	Aliases: []string{"open-interest"},
	Short:   "Open interest for a specific option over time",
	Args:    cobra.ExactArgs(1),
	Example: `  laevitas options oi {{OPT_C}} -p 7d
  laevitas options oi {{OPT_C}} -p 30d -r 1d`,
	Run: func(cmd *cobra.Command, args []string) {
		client, _ := cmdutil.MustClient()
		params := oiFlags.ToParams()
		params.InstrumentName = args[0]
		cmdutil.RunAndPrint(client, api.OptionsOpenInterest, params)
	},
}

var volFlags cmdutil.CommonFlags

var volCmd = &cobra.Command{
	Use:   "volatility <instrument>",
	Short: "Implied volatility and Greeks for a specific option",
	Args:  cobra.ExactArgs(1),
	Example: `  laevitas options volatility {{OPT_C}} -p 24h
  laevitas options volatility {{OPT_C}} -p 7d -r 1h`,
	Run: func(cmd *cobra.Command, args []string) {
		client, _ := cmdutil.MustClient()
		params := volFlags.ToParams()
		params.InstrumentName = args[0]
		cmdutil.RunAndPrint(client, api.OptionsVolatility, params)
	},
}

var level1Flags cmdutil.CommonFlags

var level1Cmd = &cobra.Command{
	Use:   "level1 <instrument>",
	Short: "Best bid/ask data for an option",
	Args:  cobra.ExactArgs(1),
	Example: `  laevitas options level1 {{OPT_C}} -p 24h
  laevitas options level1 {{OPT_C}} -p 3d -r 1h`,
	Run: func(cmd *cobra.Command, args []string) {
		client, _ := cmdutil.MustClient()
		params := level1Flags.ToParams()
		params.InstrumentName = args[0]
		cmdutil.RunAndPrint(client, api.OptionsLevel1, params)
	},
}

var tickerFlags cmdutil.CommonFlags

var tickerCmd = &cobra.Command{
	Use:   "ticker <instrument>",
	Short: "Historical ticker — IV surface, Greeks, OI by strike",
	Args:  cobra.ExactArgs(1),
	Example: `  laevitas options ticker {{OPT_C}} -p 24h
  laevitas options ticker {{OPT_C}} -p 7d -r 1h`,
	Run: func(cmd *cobra.Command, args []string) {
		client, _ := cmdutil.MustClient()
		params := tickerFlags.ToParams()
		params.InstrumentName = args[0]
		cmdutil.RunAndPrint(client, api.OptionsTickerHistory, params)
	},
}

var volumeFlags cmdutil.CommonFlags

var volumeCmd = &cobra.Command{
	Use:   "volume <instrument>",
	Short: "24h rolling volume for an option",
	Args:  cobra.ExactArgs(1),
	Example: `  laevitas options volume {{OPT_C}} -p 24h
  laevitas options volume {{OPT_C}} -p 7d -r 1h`,
	Run: func(cmd *cobra.Command, args []string) {
		client, _ := cmdutil.MustClient()
		params := volumeFlags.ToParams()
		params.InstrumentName = args[0]
		cmdutil.RunAndPrint(client, api.OptionsVolume, params)
	},
}

var refPriceFlags cmdutil.CommonFlags

var refPriceCmd = &cobra.Command{
	Use:   "ref-price <instrument>",
	Short: "Mark price and index price OHLC",
	Args:  cobra.ExactArgs(1),
	Example: `  laevitas options ref-price {{OPT_C}} -p 24h
  laevitas options ref-price {{OPT_C}} -p 7d -r 1h`,
	Run: func(cmd *cobra.Command, args []string) {
		client, _ := cmdutil.MustClient()
		params := refPriceFlags.ToParams()
		params.InstrumentName = args[0]
		params.Exchange = cmdutil.Exchange
		cmdutil.RunAndPrint(client, api.OptionsReferencePrice, params)
	},
}

var metadataCmd = &cobra.Command{
	Use:     "metadata <instrument>",
	Short:   "Data availability info",
	Args:    cobra.ExactArgs(1),
	Example: `  laevitas options metadata {{OPT_C}}`,
	Run: func(cmd *cobra.Command, args []string) {
		client, _ := cmdutil.MustClient()
		params := &api.RequestParams{
			InstrumentName: args[0],
			Exchange:       cmdutil.Exchange,
		}
		cmdutil.RunAndPrint(client, api.OptionsMetadata, params)
	},
}

// ─── Vol-Surface subcommand group (under options) ───────────────────────────

var VolSurfaceCmd = &cobra.Command{
	Use:     "vol-surface",
	Aliases: []string{"vol-surf", "vs"},
	Short:   "Volatility surface — ATM IV, skew, butterfly, term structure",
	Long: `Access volatility surface data: ATM implied volatility, 25-delta skew,
butterfly spreads, and interpolated term structure.

Examples:
  laevitas options vol-surface snapshot --currency BTC
  laevitas options vol-surface term-structure --currency BTC
  laevitas options vol-surface history --currency BTC --maturity {{MAT}} -r 1h`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error { return cmd.Help() },
}

var vsSnapshotFlags struct {
	Currency   string
	Date       string
	Resolution string
}

var vsSnapshotCmd = &cobra.Command{
	Use:   "snapshot",
	Short: "Vol surface across ALL maturities at a point in time",
	Example: `  laevitas options vol-surface snapshot --currency BTC
  laevitas options vol-surface snapshot --currency ETH`,
	Run: func(cmd *cobra.Command, args []string) {
		client, _ := cmdutil.MustClient()
		params := &api.RequestParams{
			Exchange:   cmdutil.Exchange,
			Currency:   vsSnapshotFlags.Currency,
			Date:       vsSnapshotFlags.Date,
			Resolution: vsSnapshotFlags.Resolution,
		}
		cmdutil.RunAndPrint(client, api.VolSurfaceByExpiry, params)
	},
}

var vsTSFlags struct {
	Currency   string
	Date       string
	Resolution string
}

var vsTSCmd = &cobra.Command{
	Use:     "term-structure",
	Aliases: []string{"ts"},
	Short:   "Interpolated constant-maturity term structure (1d to 365d)",
	Example: `  laevitas options vol-surface term-structure --currency BTC
  laevitas options vol-surface ts --currency ETH`,
	Run: func(cmd *cobra.Command, args []string) {
		client, _ := cmdutil.MustClient()
		params := &api.RequestParams{
			Exchange:   cmdutil.Exchange,
			Currency:   vsTSFlags.Currency,
			Date:       vsTSFlags.Date,
			Resolution: vsTSFlags.Resolution,
		}
		cmdutil.RunAndPrint(client, api.VolSurfaceByTenor, params)
	},
}

var vsHistFlags struct {
	cmdutil.CommonFlags
	Maturity string
}

var vsHistCmd = &cobra.Command{
	Use:     "history",
	Short:   "Historical vol surface data for a specific maturity",
	Example: `  laevitas options vol-surface history --currency BTC --maturity {{MAT}} -p 7d -r 1h`,
	Run: func(cmd *cobra.Command, args []string) {
		client, _ := cmdutil.MustClient()
		params := vsHistFlags.CommonFlags.ToParams()
		params.Maturity = vsHistFlags.Maturity
		cmdutil.RunAndPrint(client, api.VolSurfaceByTime, params)
	},
}

func init() {
	cmdutil.AddCommonFlags(catalogCmd, &catalogFlags.CommonFlags)
	catalogCmd.Flags().StringVar(&catalogFlags.Maturity, "maturity", "", "Filter by maturity (e.g. "+cmdutil.ExampleMaturity()+")")
	catalogCmd.Flags().StringVar(&catalogFlags.OptionType, "option-type", "", "Filter: C (call) or P (put)")
	catalogCmd.Flags().Float64Var(&catalogFlags.StrikeMin, "strike-min", 0, "Min strike price")
	catalogCmd.Flags().Float64Var(&catalogFlags.StrikeMax, "strike-max", 0, "Max strike price")

	snapshotCmd.Flags().StringVar(&snapshotFlags.Currency, "currency", "", "Base currency (required unless --instrument is set)")
	snapshotCmd.Flags().StringVar(&snapshotFlags.InstrumentName, "instrument", "", "Single option instrument (e.g. "+cmdutil.ExampleOptionInstrument("BTC", 100000, "C")+")")
	snapshotCmd.Flags().StringVar(&snapshotFlags.Date, "date", "", "Snapshot datetime (ISO 8601)")

	flowCmd.Flags().StringVar(&flowFlags.Currency, "currency", "", "Base currency (required)")
	flowCmd.Flags().StringVar(&flowFlags.Start, "start", "", "Start datetime (ISO 8601)")
	flowCmd.Flags().StringVar(&flowFlags.End, "end", "", "End datetime (ISO 8601)")
	flowCmd.Flags().Float64Var(&flowFlags.MinPremium, "min-premium", 0, "Min premium USD per trade")
	flowCmd.Flags().IntVar(&flowFlags.TopN, "top-n", 10, "Number of notable trades / active strikes")
	_ = flowCmd.MarkFlagRequired("currency")

	cmdutil.AddCommonFlags(tradesCmd, &tradesFlags.CommonFlags)
	tradesCmd.Flags().StringVar(&tradesFlags.InstrumentName, "instrument", "", "Specific option instrument")
	tradesCmd.Flags().StringVar(&tradesFlags.BlockTradeID, "block-trade-id", "", "Filter all legs of a specific block trade ID")
	tradesCmd.Flags().StringVar(&tradesFlags.Direction, "direction", "", "Filter: buy or sell")
	tradesCmd.Flags().StringVar(&tradesFlags.OptionType, "type", "", "Filter: C (call) or P (put)")
	tradesCmd.Flags().StringVar(&tradesFlags.OptionType, "option-type", "", "Filter: C (call) or P (put)")
	tradesCmd.Flags().MarkHidden("option-type")
	tradesCmd.Flags().StringVar(&tradesFlags.Maturity, "maturity", "", "Filter by maturity (e.g. "+cmdutil.ExampleMaturity()+")")
	tradesCmd.Flags().Float64Var(&tradesFlags.MinPremium, "min-premium", 0, "Min premium USD")
	tradesCmd.Flags().Float64Var(&tradesFlags.MinNotional, "min-notional", 0, "Min notional USD")
	tradesCmd.Flags().StringVar(&tradesFlags.Sort, "sort", "", "Sort: timestamp, premium_usd, notional, amount")
	tradesCmd.Flags().BoolVar(&tradesFlags.BlockOnly, "block-only", false, "Only block trades")
	tradesCmd.Flags().BoolVar(&tradesFlags.OpeningOnly, "opening-only", false, "Only opening trades")
	tradesCmd.Flags().IntVar(&tradesFlags.TopN, "top-n", 0, "Return top N trades (no pagination)")

	cmdutil.AddCommonFlags(tradesSummaryCmd, &tradesSummaryFlags.CommonFlags)
	tradesSummaryCmd.Flags().StringVar(&tradesSummaryFlags.GroupBy, "group-by", "", "Group axis (required): exchange, instrument_name, strike, maturity, option_type, direction, strategy, block_trade_id")
	tradesSummaryCmd.Flags().StringVar(&tradesSummaryFlags.SortBy, "sort-by", "", "Sort buckets by: volume, notional, premium_usd")
	tradesSummaryCmd.Flags().StringVar(&tradesSummaryFlags.Direction, "direction", "", "Filter: buy or sell")
	tradesSummaryCmd.Flags().BoolVar(&tradesSummaryFlags.BlockOnly, "block-only", false, "Only block trades")
	tradesSummaryCmd.Flags().BoolVar(&tradesSummaryFlags.OpeningOnly, "opening-only", false, "Only opening trades")
	tradesSummaryCmd.Flags().StringVar(&tradesSummaryFlags.OptionType, "type", "", "Filter: C (call) or P (put)")
	tradesSummaryCmd.Flags().StringVar(&tradesSummaryFlags.OptionType, "option-type", "", "Filter: C (call) or P (put)")
	tradesSummaryCmd.Flags().MarkHidden("option-type")
	tradesSummaryCmd.Flags().StringVar(&tradesSummaryFlags.Maturity, "maturity", "", "Filter by maturity (e.g. "+cmdutil.ExampleMaturity()+")")
	tradesSummaryCmd.Flags().Float64Var(&tradesSummaryFlags.MinPremium, "min-premium", 0, "Min premium USD")
	tradesSummaryCmd.Flags().Float64Var(&tradesSummaryFlags.MinNotional, "min-notional", 0, "Min notional USD")
	tradesSummaryCmd.Flags().StringVar(&tradesSummaryFlags.Strategy, "strategy", "", "Filter by strategy")
	_ = tradesSummaryCmd.MarkFlagRequired("group-by")

	cmdutil.AddCommonFlags(ohlcvCmd, &ohlcvFlags)
	cmdutil.AddCommonFlags(oiCmd, &oiFlags)
	cmdutil.AddCommonFlags(volCmd, &volFlags)
	cmdutil.AddCommonFlags(level1Cmd, &level1Flags)
	cmdutil.AddCommonFlags(tickerCmd, &tickerFlags)
	cmdutil.AddCommonFlags(volumeCmd, &volumeFlags)
	cmdutil.AddCommonFlags(refPriceCmd, &refPriceFlags)

	// Vol-surface sub-subcommands
	vsSnapshotCmd.Flags().StringVar(&vsSnapshotFlags.Currency, "currency", "", "Base currency (required)")
	vsSnapshotCmd.Flags().StringVar(&vsSnapshotFlags.Date, "date", "", "Snapshot datetime (ISO 8601)")
	vsSnapshotCmd.Flags().StringVarP(&vsSnapshotFlags.Resolution, "resolution", "r", "1m", "Resolution")
	_ = vsSnapshotCmd.MarkFlagRequired("currency")

	vsTSCmd.Flags().StringVar(&vsTSFlags.Currency, "currency", "", "Base currency (required)")
	vsTSCmd.Flags().StringVar(&vsTSFlags.Date, "date", "", "Snapshot datetime (ISO 8601)")
	vsTSCmd.Flags().StringVarP(&vsTSFlags.Resolution, "resolution", "r", "1m", "Resolution")
	_ = vsTSCmd.MarkFlagRequired("currency")

	cmdutil.AddCommonFlags(vsHistCmd, &vsHistFlags.CommonFlags)
	vsHistCmd.Flags().StringVar(&vsHistFlags.Maturity, "maturity", "", "Maturity (required, e.g. "+cmdutil.ExampleMaturity()+")")
	_ = vsHistCmd.MarkFlagRequired("currency")
	_ = vsHistCmd.MarkFlagRequired("maturity")

	VolSurfaceCmd.AddCommand(vsSnapshotCmd)
	VolSurfaceCmd.AddCommand(vsTSCmd)
	VolSurfaceCmd.AddCommand(vsHistCmd)

	initGEX()

	Cmd.AddCommand(catalogCmd)
	Cmd.AddCommand(snapshotCmd)
	Cmd.AddCommand(flowCmd)
	Cmd.AddCommand(tradesCmd)
	Cmd.AddCommand(tradesSummaryCmd)
	Cmd.AddCommand(ohlcvCmd)
	Cmd.AddCommand(oiCmd)
	Cmd.AddCommand(volCmd)
	Cmd.AddCommand(level1Cmd)
	Cmd.AddCommand(tickerCmd)
	Cmd.AddCommand(volumeCmd)
	Cmd.AddCommand(refPriceCmd)
	Cmd.AddCommand(metadataCmd)
	Cmd.AddCommand(VolSurfaceCmd)
	Cmd.AddCommand(GEXCmd)
}
