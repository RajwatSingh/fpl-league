package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"fplleague/fpl"
)

// defaultLeague is Gullu League 3.0 — the league this tool is pointed at
// unless something says otherwise. Also the fallback for the web UI and the
// HTTP API, so every entry point agrees on one default.
const defaultLeague = 580906

func main() {
	var (
		leagueID    = flag.Int("league", defaultLeague, "classic league id (from the FPL league URL)")
		gw          = flag.Int("gw", 0, "gameweek to report on (default: current)")
		season      = flag.Bool("season", false, "show season totals instead of a single gameweek")
		monthly     = flag.Bool("monthly", false, "show monthly (phase) standings instead of a single gameweek")
		month       = flag.String("month", "", "with -monthly, show only this month (e.g. August); default is all")
		detail      = flag.Bool("transfers", false, "list each transfer with player names")
		sortBy      = flag.String("sort", "rank", "sort by: rank, gw, bench, hits, gwrank, wins, benchwins")
		maxManagers = flag.Int("max", 0, "cap the number of managers fetched (0 = all)")
		concurrency = flag.Int("concurrency", 6, "simultaneous API requests")
		asJSON      = flag.Bool("json", false, "emit JSON instead of a table")
		serveAddr   = flag.String("serve", "", "run the web UI on this address, e.g. :8080")
	)
	flag.Parse()

	// Vercel's Go preset starts the binary with no arguments and expects it to
	// listen on $PORT. Locally the -serve flag does the same job, so either
	// route lands in the same server.
	addr := *serveAddr
	if addr == "" {
		if port := os.Getenv("PORT"); port != "" {
			addr = ":" + port
		}
	}

	if addr != "" {
		if err := serve(addr, *concurrency); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		return
	}

	if *leagueID <= 0 {
		fmt.Fprintln(os.Stderr, "usage: fplleague [-league <id>] [-gw n] [-season] [-transfers]")
		flag.PrintDefaults()
		os.Exit(2)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	start := time.Now()
	client := fpl.NewClient()
	rep, err := client.BuildReport(ctx, *leagueID, fpl.Options{
		GW:          *gw,
		MaxManagers: *maxManagers,
		Concurrency: *concurrency,
		WithDetail:  *detail || *season,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		return
	}

	switch {
	case *monthly:
		printMonthly(rep, *month)
	case *season:
		printSeason(rep, *sortBy)
	default:
		printGameweek(rep, *sortBy, *detail)
	}
	fmt.Fprintf(os.Stderr, "\n(%d managers in %s)\n", len(rep.Gameweek), time.Since(start).Round(time.Millisecond))
}

func printGameweek(rep *fpl.Report, sortBy string, detail bool) {
	fmt.Printf("%s  —  %s\n", rep.League.Name, rep.Event.Name)
	if rep.Provisional {
		fmt.Println("Provisional: this gameweek is not finalised, so ranks, bonus and bench points can still move.")
	}
	if rep.NewEntries > 0 {
		fmt.Printf("%d manager(s) joined recently and are not yet ranked.\n", rep.NewEntries)
	}
	fmt.Println()

	rows := append([]fpl.ManagerGW(nil), rep.Gameweek...)
	sortGameweek(rows, sortBy)

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "#\tMANAGER\tTEAM\tGW\tHIT\tBENCH\tCHIP\tTF\tGW RANK\tVALUE\tBANK\tTOTAL")
	for _, r := range rows {
		if !r.Played {
			fmt.Fprintf(w, "%d\t%s\t%s\t—\t—\t—\t—\t—\t—\t—\t—\t%d\n",
				r.LeagueRank, trunc(r.Manager, 20), trunc(r.Entry, 20), r.Total)
			continue
		}
		bench := fmt.Sprintf("%d", r.Bench)
		if r.BenchDerived {
			bench += "^"
		}
		hit := "-"
		if r.Hit > 0 {
			hit = fmt.Sprintf("-%d", r.Hit)
		}
		fmt.Fprintf(w, "%d\t%s\t%s\t%d\t%s\t%s\t%s\t%d\t%s\t%s\t%s\t%d\n",
			r.LeagueRank, trunc(r.Manager, 20)+badges(r), trunc(r.Entry, 18),
			r.NetPoints, hit, bench, dash(r.Chip), r.Transfers, comma(r.GWRank),
			money(r.Value)+change(r.ValueChange), money(r.Bank), r.Total)
	}
	w.Flush()

	fmt.Println("\nGW is net of the transfer hit.  * = won this gameweek  ~ = most points benched")
	fmt.Println("A bench value ending in ^ is recomputed because Bench Boost reports 0.")
	fmt.Println("VALUE is team value including what is in the BANK, with its change since the previous gameweek.")

	if detail {
		printTransferDetail(rep, rows)
	}
}

func printTransferDetail(rep *fpl.Report, rows []fpl.ManagerGW) {
	fmt.Printf("\nTransfers in %s\n\n", rep.Event.Name)
	any := false
	for _, r := range rows {
		if len(r.TransferDetail) == 0 {
			continue
		}
		any = true
		hit := ""
		if r.Hit > 0 {
			hit = fmt.Sprintf("  (-%d)", r.Hit)
		}
		fmt.Printf("  %s%s\n", r.Manager, hit)
		for _, t := range r.TransferDetail {
			fmt.Printf("      %s → %s\n",
				rep.PlayerNames[t.Out], rep.PlayerNames[t.In])
		}
	}
	if !any {
		fmt.Println("  (none)")
	}
}

func printMonthly(rep *fpl.Report, month string) {
	fmt.Printf("%s  —  monthly standings\n", rep.League.Name)
	if len(rep.Monthly) == 0 {
		fmt.Println("\n(no month has started yet)")
		return
	}

	phases := rep.Monthly
	if month != "" {
		phases = nil
		for _, ph := range rep.Monthly {
			if strings.EqualFold(ph.Name, month) {
				phases = append(phases, ph)
			}
		}
		if len(phases) == 0 {
			names := make([]string, len(rep.Monthly))
			for i, ph := range rep.Monthly {
				names[i] = ph.Name
			}
			fmt.Printf("\nno such month %q. Available: %s\n", month, strings.Join(names, ", "))
			return
		}
	}

	for _, ph := range phases {
		status := "provisional"
		if ph.Complete {
			status = "final"
		}
		fmt.Printf("\n%s (GW%d-%d, %s)\n", ph.Name, ph.StartEvent, ph.StopEvent, status)
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "#\tMANAGER\tTEAM\tPOINTS")
		for i, r := range ph.Standings {
			win := ""
			if r.Won {
				win = " *"
			}
			fmt.Fprintf(w, "%d\t%s\t%s\t%d\n", i+1, trunc(r.Manager, 20)+win, trunc(r.Entry, 20), r.Points)
		}
		w.Flush()
	}
	fmt.Println("\n* = won that month. A month stays provisional until its last gameweek is finalised.")
}

func printSeason(rep *fpl.Report, sortBy string) {
	fmt.Printf("%s  —  season to %s\n\n", rep.League.Name, rep.Event.Name)

	rows := append([]fpl.ManagerSeason(nil), rep.Season...)
	sortSeason(rows, sortBy)

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "#\tMANAGER\tTEAM\tTOTAL\tWINS\tMONTHS\tBENCH W\tBENCHED\tHITS\tTF\tBEST GW\tVALUE\tBANK\tCHIPS USED")
	for _, r := range rows {
		best := "—"
		if r.BestGW > 0 {
			best = fmt.Sprintf("%d (GW%d)", r.BestGWPoints, r.BestGW)
		}
		hits := "-"
		if r.HitsTotal > 0 {
			hits = fmt.Sprintf("-%d", r.HitsTotal)
		}
		fmt.Fprintf(w, "%d\t%s\t%s\t%d\t%s\t%s\t%s\t%d\t%s\t%d\t%s\t%s\t%s\t%s\n",
			r.LeagueRank, trunc(r.Manager, 20), trunc(r.Entry, 18),
			r.Total, count(r.GWWins), count(r.MonthWins), count(r.BenchWins), r.BenchTotal, hits,
			r.TransfersTotal, best, money(r.Value)+change(r.ValueChange), money(r.Bank), chipList(r.ChipsUsed))
	}
	w.Flush()
	fmt.Println("\nWINS is gameweeks won on net points; BENCH W is gameweeks with the most points benched.")
	fmt.Println("BENCHED is season-long points left on the bench (0 for any Bench Boost week).")
}

// money renders the API's tenths of a million as the FPL site does: £104.4m.
func money(tenths int) string {
	return fmt.Sprintf("£%d.%dm", tenths/10, tenths%10)
}

// change is a value movement in £m, e.g. " +0.2"; blank when flat or unknown.
func change(d *int) string {
	if d == nil || *d == 0 {
		return ""
	}
	sign, n := "+", *d
	if n < 0 {
		sign, n = "-", -n
	}
	return fmt.Sprintf(" %s%d.%d", sign, n/10, n%10)
}

func chipList(chips []fpl.ChipPlay) string {
	if len(chips) == 0 {
		return "—"
	}
	parts := make([]string, 0, len(chips))
	for _, c := range chips {
		parts = append(parts, fmt.Sprintf("%s(%d)", fpl.ChipLabel(c.Name), c.Event))
	}
	return strings.Join(parts, " ")
}

func sortGameweek(rows []fpl.ManagerGW, by string) {
	switch by {
	case "gw":
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].NetPoints > rows[j].NetPoints })
	case "bench":
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].Bench > rows[j].Bench })
	case "hits":
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].Hit > rows[j].Hit })
	case "wins":
		sort.SliceStable(rows, func(i, j int) bool { return boolRank(rows[i].WonGW) > boolRank(rows[j].WonGW) })
	case "benchwins":
		sort.SliceStable(rows, func(i, j int) bool { return boolRank(rows[i].WonBench) > boolRank(rows[j].WonBench) })
	case "gwrank":
		sort.SliceStable(rows, func(i, j int) bool {
			if rows[i].GWRank == 0 {
				return false
			}
			if rows[j].GWRank == 0 {
				return true
			}
			return rows[i].GWRank < rows[j].GWRank
		})
	default:
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].LeagueRank < rows[j].LeagueRank })
	}
}

func sortSeason(rows []fpl.ManagerSeason, by string) {
	switch by {
	case "bench":
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].BenchTotal > rows[j].BenchTotal })
	case "hits":
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].HitsTotal > rows[j].HitsTotal })
	case "wins":
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].GWWins > rows[j].GWWins })
	case "benchwins":
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].BenchWins > rows[j].BenchWins })
	default:
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].LeagueRank < rows[j].LeagueRank })
	}
}

func trunc(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n-1]) + "…"
}

// badges marks the winners of the gameweek being displayed. Both are text, so
// they survive a pipe into a file the same way the rest of the table does.
func badges(r fpl.ManagerGW) string {
	out := ""
	if r.WonGW {
		out += " *"
	}
	if r.WonBench {
		out += " ~"
	}
	return out
}

// boolRank lets a "did they win this week" flag drive a sort.
func boolRank(b bool) int {
	if b {
		return 1
	}
	return 0
}

func count(n int) string {
	if n == 0 {
		return "-"
	}
	return fmt.Sprintf("%d", n)
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func comma(n int) string {
	if n == 0 {
		return "—"
	}
	s := fmt.Sprintf("%d", n)
	var out []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, c)
	}
	return string(out)
}
