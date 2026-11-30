package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/moneyout/bmwclient"
	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/recon"
	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/moneyout/transfer"
)

// WIB is reconciliation's business day: a WIB calendar day (P§3.7).
var WIB = time.FixedZone("WIB", 7*60*60)

// Exception types (recon_exceptions.type), by check (T§8).
const (
	ExBankStatus     = "bank_status_mismatch" // 1: the bank's status for an attempt isn't MOM's
	ExCoreAckMissing = "core_ack_missing"     // 2: a terminal transfer the core never acknowledged
	ExCoreMissing    = "core_entry_missing"   // 2: the acknowledged core transaction doesn't exist
	ExCoreMismatch   = "core_entry_mismatch"  // 2: it exists but isn't the entry the outcome maps to
	ExCommandMissing = "command_missing"      // 2: a do_transfer on the commands topic with no transfer
	ExJournal        = "journal_mismatch"     // 3: the row and money-out.journal.v1 disagree
	ExStale          = "stale"                // 4: still not final past MOM_RECON_STALE_AFTER
)

// ErrReconBusy is another run of the same date in progress.
var ErrReconBusy = errors.New("recon: a run for that date is in progress")

// BankInquirer asks a bank middleware for an attempt's status (bmwclient).
type BankInquirer interface {
	Inquire(ctx context.Context, bmw, transferID, requestID string) bmwclient.Outcome
}

type ReconConfig struct {
	At            time.Duration // MOM_RECON_AT: when the daily run starts, after midnight WIB (01:00)
	StaleAfter    time.Duration // MOM_RECON_STALE_AFTER: check 4's threshold
	AckAfter      time.Duration // MOM_RECON_ACK_AFTER: how long a terminal transfer may wait for the core's ack
	JournalSettle time.Duration // MOM_RECON_JOURNAL_SETTLE: a row changed this recently may not be on the journal topic yet
	Timeout       time.Duration // one run's limit
}

// Reconciler is the daily reconciliation (T§8, P§3.7). It reports and flags:
// it never moves money and never changes a terminal state. A mismatch is a
// recon_exceptions row, a ReconExceptionRaised journal event, and, for a
// transfer that isn't final yet, NEEDS_MANUAL_REVIEW (review_reason recon).
type Reconciler struct {
	store    *repository.Store
	cfg      ReconConfig
	banks    BankInquirer
	lookback func(bmw string) time.Duration
	core     recon.CoreReader
	topics   recon.TopicReader
	now      func() time.Time
}

func NewReconciler(store *repository.Store, cfg ReconConfig) *Reconciler {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 30 * time.Minute
	}
	return &Reconciler{store: store, cfg: cfg, now: time.Now}
}

// WithBanks turns on check 1, within each bank middleware's look-back.
func (r *Reconciler) WithBanks(b BankInquirer, lookback func(bmw string) time.Duration) *Reconciler {
	r.banks, r.lookback = b, lookback
	return r
}

// WithCore turns on check 2's comparison with the core's entries.
func (r *Reconciler) WithCore(c recon.CoreReader) *Reconciler { r.core = c; return r }

// WithTopics turns on the checks that read Kafka: commands (2) and the journal (3).
func (r *Reconciler) WithTopics(t recon.TopicReader) *Reconciler { r.topics = t; return r }

// WithClock replaces the clock (tests).
func (r *Reconciler) WithClock(now func() time.Time) *Reconciler { r.now = now; return r }

// CheckTotals is one check's counts. Unverified: no answer that could be
// compared (a bank middleware that didn't answer, an ack still due, a row
// changed too recently); Skipped: out of scope (past the look-back, not
// configured, an invalid command).
type CheckTotals struct {
	Checked    int    `json:"checked"`
	Matched    int    `json:"matched"`
	Mismatched int    `json:"mismatched"`
	Unverified int    `json:"unverified"`
	Skipped    int    `json:"skipped"`
	Note       string `json:"note,omitempty"`
}

// RouteTotals are one bank middleware and rail's transfers of the day (by
// the transfer's current attempt; "-" before any).
type RouteTotals struct {
	BankMiddleware string `json:"bank_middleware"`
	Rail           string `json:"rail"`
	Transfers      int    `json:"transfers"`
	Amount         int64  `json:"amount"`
	Matched        int    `json:"matched"`
	Mismatched     int    `json:"mismatched"`
}

// ReconReport is a run's result, stored as recon_runs.totals.
type ReconReport struct {
	RunID         int64                  `json:"run_id"`
	BusinessDate  string                 `json:"business_date"`
	Transfers     int                    `json:"transfers"` // received on the date
	Amount        int64                  `json:"amount"`    // their sum, minor units
	Currency      string                 `json:"currency"`
	Matched       int                    `json:"matched"`    // of those, transfers with no exception
	Mismatched    int                    `json:"mismatched"` // with at least one
	Exceptions    int                    `json:"exceptions"` // found by this run, stale ones and other days' transfers included
	NewExceptions int                    `json:"new_exceptions"`
	ByRoute       []RouteTotals          `json:"by_route"`
	Checks        map[string]CheckTotals `json:"checks"` // bank, core, commands, journal, stale, statements
}

type finding struct {
	ex   repository.ReconException
	park bool // a transfer that isn't final goes to NEEDS_MANUAL_REVIEW
}

// RunDue is the leader job recon: once a day, at At after midnight WIB, it
// reconciles the day before, unless that day already has a run that ended ok.
func (r *Reconciler) RunDue(ctx context.Context) error {
	now := r.now().In(WIB)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, WIB)
	if now.Before(today.Add(r.cfg.At)) {
		return nil
	}
	d := today.AddDate(0, 0, -1)
	done, err := r.store.HasReconRun(ctx, d)
	if err != nil || done {
		return err
	}
	if _, err := r.Run(ctx, d, "schedule"); err != nil && !errors.Is(err, ErrReconBusy) {
		return err
	}
	return nil
}

// Run reconciles business date d (its WIB calendar day). Re-running a date
// raises nothing raised before, and changes nothing but the new run's row.
func (r *Reconciler) Run(ctx context.Context, d time.Time, trigger string) (ReconReport, error) {
	log := logger.FromContext(ctx)
	d = time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, WIB)
	date := d.Format(time.DateOnly)
	ctx, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
	defer cancel()
	release, ok, err := r.store.LockRecon(ctx, d)
	if err != nil {
		log.ErrorContext(ctx, "reconciliation failed", "event", "transfer.recon", "outcome", "failure", "reason", "pg_error",
			"error", err, "business_date", date)
		return ReconReport{}, err
	}
	if !ok {
		log.WarnContext(ctx, "reconciliation already running for the date", "event", "transfer.recon", "outcome", "denied",
			"reason", "run_in_progress", "business_date", date)
		return ReconReport{}, ErrReconBusy
	}
	defer release()
	start := r.now()
	runID, err := r.store.StartReconRun(ctx, d, trigger)
	if err != nil {
		log.ErrorContext(ctx, "reconciliation failed", "event", "transfer.recon", "outcome", "failure", "reason", "pg_error",
			"error", err, "business_date", date)
		return ReconReport{}, err
	}
	rep, err := r.run(ctx, d, runID)
	totals, _ := json.Marshal(rep)
	if err != nil {
		reason := "pg_error"
		var re *readError
		if errors.As(err, &re) {
			reason = re.reason
		}
		log.ErrorContext(ctx, "reconciliation failed", "event", "transfer.recon", "outcome", "failure", "reason", reason,
			"error", err, "business_date", date, "run_id", runID)
		if ferr := r.store.FinishReconRun(context.WithoutCancel(ctx), runID, "failed", totals, err.Error()); ferr != nil {
			err = errors.Join(err, ferr)
		}
		return rep, err
	}
	if err := r.store.FinishReconRun(ctx, runID, "ok", totals, ""); err != nil {
		log.ErrorContext(ctx, "reconciliation failed", "event", "transfer.recon", "outcome", "failure", "reason", "pg_error",
			"error", err, "business_date", date, "run_id", runID)
		return rep, err
	}
	attrs := []any{"event", "transfer.recon", "business_date", date, "run_id", runID, "trigger", trigger,
		"transfers", rep.Transfers, "amount", rep.Amount, "currency", rep.Currency, "matched", rep.Matched, "mismatched", rep.Mismatched,
		"exceptions", rep.Exceptions, "new_exceptions", rep.NewExceptions, "by_route", rep.ByRoute, "checks", rep.Checks,
		"duration_ms", float64(r.now().Sub(start).Microseconds()) / 1000}
	if rep.Exceptions > 0 {
		log.ErrorContext(ctx, "reconciliation found exceptions", append(attrs, "outcome", "failure", "reason", "mismatches_found")...)
	} else {
		log.InfoContext(ctx, "reconciliation clean", append(attrs, "outcome", "success")...)
	}
	return rep, nil
}

// readError is a dependency that failed the whole run (not one comparison).
type readError struct {
	reason string
	err    error
}

func (e *readError) Error() string { return e.err.Error() }
func (e *readError) Unwrap() error { return e.err }

func (r *Reconciler) run(ctx context.Context, d time.Time, runID int64) (ReconReport, error) {
	from, to := d, d.AddDate(0, 0, 1)
	rep := ReconReport{RunID: runID, BusinessDate: d.Format(time.DateOnly), Currency: "IDR", Checks: map[string]CheckTotals{}}
	transfers, err := r.store.ReconTransfers(ctx, from, to)
	if err != nil {
		return rep, err
	}
	attempts, err := r.store.ReconAttempts(ctx, from, to)
	if err != nil {
		return rep, err
	}
	var all []finding
	add := func(name string, fs []finding, t CheckTotals, err error) error {
		rep.Checks[name] = t
		all = append(all, fs...)
		return err
	}
	fs, t := r.checkBanks(ctx, d, runID, attempts)
	_ = add("bank", fs, t, nil)
	fs, t = r.checkCore(ctx, d, runID, transfers)
	_ = add("core", fs, t, nil)
	fs, t, err = r.checkCommands(ctx, d, runID, from, to)
	if err := add("commands", fs, t, err); err != nil {
		return rep, err
	}
	fs, t, err = r.checkJournal(ctx, d, runID, from, transfers)
	if err := add("journal", fs, t, err); err != nil {
		return rep, err
	}
	stale, err := r.store.ReconStale(ctx, r.now().Add(-r.cfg.StaleAfter))
	if err != nil {
		return rep, err
	}
	fs, t = r.checkStale(d, runID, stale)
	_ = add("stale", fs, t, nil)
	// Check 5 (T§8): no bank contract defines a statement (recon.StatementSource).
	rep.Checks["statements"] = CheckTotals{Note: "not_implemented"}

	sort.SliceStable(all, func(i, j int) bool { return all[i].ex.Check < all[j].ex.Check })
	for _, f := range all {
		created, err := r.raise(ctx, f)
		if err != nil {
			return rep, err
		}
		rep.Exceptions++
		if created {
			rep.NewExceptions++
		}
	}
	return rep, r.totals(ctx, &rep, transfers, all)
}

// checkBanks is check 1: every attempt of the day that reached a bank, asked
// of its bank middleware, within that middleware's look-back.
func (r *Reconciler) checkBanks(ctx context.Context, d time.Time, runID int64, attempts []repository.Attempt) ([]finding, CheckTotals) {
	var t CheckTotals
	if r.banks == nil {
		t.Skipped, t.Note = len(attempts), "no bank middlewares configured"
		return nil, t
	}
	var out []finding
	for _, a := range attempts {
		if r.now().Sub(a.CreatedAt) > r.lookback(a.BankMiddleware) {
			t.Skipped++
			continue
		}
		t.Checked++
		o := r.banks.Inquire(ctx, a.BankMiddleware, a.TransferID, a.RequestID)
		bank := o.Result.Status
		momFinal := a.Status == string(contract.StatusSucceeded) || a.Status == string(contract.StatusFailed)
		bankFinal := terminal(bank)
		switch {
		case o.Reason != "ok" || bank == contract.StatusUnknown:
			t.Unverified++ // the middleware didn't answer, or can't tell: nothing to compare
		case momFinal && bankFinal && a.Status == string(bank):
			t.Matched++
		case !momFinal && !bankFinal:
			t.Unverified++ // still in flight on both sides: check 4 lists it if it stays so
		default: // final on one side only, or different finals (P§5 #16)
			t.Mismatched++
			out = append(out, finding{park: true, ex: repository.ReconException{RunID: runID, BusinessDate: d, TransferID: a.TransferID,
				Check: 1, Type: ExBankStatus, MOMValue: a.Status, ExternalValue: string(bank),
				BankMiddleware: a.BankMiddleware, Rail: a.Rail, AttemptNo: a.AttemptNo}})
		}
	}
	return out, t
}

// checkCore is check 2 for the day's terminal transfers: each has the core's
// ack, and the acknowledged core entry is the one its outcome maps to (T§2.3,
// H1): the debit, still SETTLED, for SUCCEEDED; the void of that debit for
// FAILED; with the transfer's amount, currency and reference.
func (r *Reconciler) checkCore(ctx context.Context, d time.Time, runID int64, transfers []repository.Transfer) ([]finding, CheckTotals) {
	var t CheckTotals
	var out []finding
	ex := func(tr repository.Transfer, typ, mom, ext string) {
		t.Mismatched++
		out = append(out, finding{ex: repository.ReconException{RunID: runID, BusinessDate: d, TransferID: tr.ID, Check: 2,
			Type: typ, MOMValue: mom, ExternalValue: ext}})
	}
	for _, tr := range transfers {
		if tr.State != transfer.Succeeded && tr.State != transfer.Failed {
			continue
		}
		t.Checked++
		if tr.CoreAck != "done" {
			if r.now().Sub(tr.UpdatedAt) < r.cfg.AckAfter {
				t.Unverified++ // the ack may still be on its way
				continue
			}
			ex(tr, ExCoreAckMissing, string(tr.State)+" core_ack="+tr.CoreAck, "no acknowledgement")
			continue
		}
		if r.core == nil {
			t.Skipped++
			continue
		}
		want := recon.CoreTransaction{ID: tr.CoreAckTransactionID, Type: "DEBIT", Status: "SETTLED", Amount: tr.Amount,
			Currency: tr.Currency, Reference: tr.ID}
		if tr.CoreAckEntry == contract.CoreEntryVoid {
			want.Type, want.OriginalTransactionID = "VOID", tr.CoreTransactionID
		}
		got, err := r.core.Transaction(ctx, tr.CoreAckTransactionID)
		switch {
		case errors.Is(err, recon.ErrCoreNotFound):
			ex(tr, ExCoreMissing, tr.CoreAckEntry+" "+describe(want), "not found")
		case err != nil:
			t.Unverified++ // ledger-api didn't answer: nothing to compare
		case tr.CoreAckEntry == contract.CoreEntryVoid && tr.CoreTransactionID == "":
			// No debit to compare the void with (a command without core_transaction_id).
			want.OriginalTransactionID = got.OriginalTransactionID
			fallthrough
		default:
			if got.Type != want.Type || got.Status != want.Status || got.Amount != want.Amount || got.Currency != want.Currency ||
				got.Reference != want.Reference || got.OriginalTransactionID != want.OriginalTransactionID {
				ex(tr, ExCoreMismatch, tr.CoreAckEntry+" "+describe(want), describe(got))
				continue
			}
			t.Matched++
		}
	}
	return out, t
}

func describe(c recon.CoreTransaction) string {
	s := fmt.Sprintf("%s %s %d %s ref=%s", c.Type, c.Status, c.Amount, c.Currency, c.Reference)
	if c.OriginalTransactionID != "" {
		s += " of=" + c.OriginalTransactionID
	}
	return s
}

// checkCommands is the rest of check 2: every valid do_transfer published on
// the date has a transfer. An invalid one was refused at intake by design.
func (r *Reconciler) checkCommands(ctx context.Context, d time.Time, runID int64, from, to time.Time) ([]finding, CheckTotals, error) {
	var t CheckTotals
	if r.topics == nil {
		t.Note = "no Kafka reader configured"
		return nil, t, nil
	}
	cmds := map[string]contract.TransferRequested{}
	err := r.topics.Read(ctx, contract.TopicCommands, from, func(rec recon.Record) error {
		if !rec.Timestamp.Before(to) {
			return nil
		}
		e, err := contract.DecodeEnvelope(rec.Value)
		var c contract.TransferRequested
		if err != nil || e.EventType != contract.EventTransferRequested || e.DecodePayload(&c) != nil || c.Validate() != nil {
			t.Skipped++
			return nil
		}
		cmds[c.TransferID] = c
		return nil
	})
	if err != nil {
		return nil, t, &readError{reason: "kafka_error", err: fmt.Errorf("read %s: %w", contract.TopicCommands, err)}
	}
	ids := make([]string, 0, len(cmds))
	for id := range cmds {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	have, err := r.store.ExistingTransfers(ctx, ids)
	if err != nil {
		return nil, t, err
	}
	var out []finding
	for _, id := range ids {
		t.Checked++
		if have[id] {
			t.Matched++
			continue
		}
		t.Mismatched++
		c := cmds[id]
		out = append(out, finding{ex: repository.ReconException{RunID: runID, BusinessDate: d, TransferID: id, Check: 2,
			Type: ExCommandMissing, MOMValue: "no transfer", ExternalValue: "do_transfer " + c.Amount.Value + " " + c.Amount.Currency}})
	}
	return out, t, nil
}

// checkJournal is check 3: each of the day's transfers is on
// money-out.journal.v1 with every version up to the row's, and the row's
// version carries the row's state.
func (r *Reconciler) checkJournal(ctx context.Context, d time.Time, runID int64, from time.Time, transfers []repository.Transfer) ([]finding, CheckTotals, error) {
	var t CheckTotals
	if r.topics == nil {
		t.Note = "no Kafka reader configured"
		return nil, t, nil
	}
	day := map[string]bool{}
	for _, tr := range transfers {
		day[tr.ID] = true
	}
	states := map[string]map[int64]string{} // transfer → version → to_state
	err := r.topics.Read(ctx, contract.TopicJournal, from, func(rec recon.Record) error {
		e, err := contract.DecodeEnvelope(rec.Value)
		if err != nil || e.StreamType != contract.StreamTransfer || !day[e.StreamID] {
			return nil
		}
		var p struct {
			ToState string `json:"to_state"`
		}
		if json.Unmarshal(e.Payload, &p) != nil {
			return nil
		}
		if states[e.StreamID] == nil {
			states[e.StreamID] = map[int64]string{}
		}
		states[e.StreamID][e.StreamVersion] = p.ToState
		return nil
	})
	if err != nil {
		return nil, t, &readError{reason: "kafka_error", err: fmt.Errorf("read %s: %w", contract.TopicJournal, err)}
	}
	var out []finding
	for _, tr := range transfers {
		if r.now().Sub(tr.UpdatedAt) < r.cfg.JournalSettle {
			t.Unverified++ // the relay may not have published it yet
			continue
		}
		t.Checked++
		mom := fmt.Sprintf("%s v%d", tr.State, tr.Version)
		ext := ""
		for v := int64(1); v <= tr.Version; v++ {
			if _, ok := states[tr.ID][v]; !ok {
				ext = fmt.Sprintf("missing v%d", v)
				break
			}
		}
		if got := states[tr.ID][tr.Version]; ext == "" && got != string(tr.State) {
			ext = fmt.Sprintf("%s v%d", got, tr.Version)
		}
		if ext == "" {
			t.Matched++
			continue
		}
		t.Mismatched++
		out = append(out, finding{park: true, ex: repository.ReconException{RunID: runID, BusinessDate: d, TransferID: tr.ID, Check: 3,
			Type: ExJournal, MOMValue: mom, ExternalValue: ext}})
	}
	return out, t, nil
}

// checkStale is check 4: listed, not parked (it may still resolve; one in
// NEEDS_MANUAL_REVIEW already waits for ops).
func (r *Reconciler) checkStale(d time.Time, runID int64, stale []repository.Transfer) ([]finding, CheckTotals) {
	t := CheckTotals{Checked: len(stale), Mismatched: len(stale)}
	out := make([]finding, 0, len(stale))
	for _, tr := range stale {
		out = append(out, finding{ex: repository.ReconException{RunID: runID, BusinessDate: d, TransferID: tr.ID, Check: 4, Type: ExStale,
			MOMValue: string(tr.State), ExternalValue: "unchanged for over " + r.cfg.StaleAfter.String()}})
	}
	return out, t
}

// raise records f once: the exception, ReconExceptionRaised on the
// transfer's journal, and NEEDS_MANUAL_REVIEW if it isn't final. A repeat
// (a re-run) changes nothing.
func (r *Reconciler) raise(ctx context.Context, f finding) (bool, error) {
	var (
		created bool
		cs      []change
		state   transfer.State
	)
	err := r.store.InTx(ctx, func(tx *repository.Tx) error {
		var err error
		if created, err = tx.InsertReconException(ctx, f.ex); err != nil || !created {
			return err
		}
		t, err := tx.LockTransfer(ctx, f.ex.TransferID)
		if errors.Is(err, repository.ErrNotFound) {
			return nil // command_missing: there's no transfer to journal on
		}
		if err != nil {
			return err
		}
		state = t.State
		detail, _ := json.Marshal(map[string]any{"type": f.ex.Type, "check": f.ex.Check, "business_date": f.ex.BusinessDate.Format(time.DateOnly),
			"mom_value": f.ex.MOMValue, "external_value": f.ex.ExternalValue, "bank_middleware": f.ex.BankMiddleware, "rail": f.ex.Rail})
		if err := record(ctx, tx, &t, contract.EventReconExceptionRaised, r.now(), contract.JournalPayload{AttemptNo: f.ex.AttemptNo, Detail: detail}); err != nil {
			return err
		}
		if !f.park || t.State.Terminal() || t.State == transfer.NeedsManualReview {
			return nil // never a terminal state (P§3.7)
		}
		c, err := park(ctx, tx, &t, r.now(), "recon", f.ex.AttemptNo)
		cs = append(cs, c)
		return err
	})
	if err != nil {
		return false, err
	}
	logChanges(ctx, cs)
	if created {
		level := logger.FromContext(ctx).ErrorContext
		if f.ex.Type == ExStale {
			level = logger.FromContext(ctx).WarnContext
		}
		attrs := []any{"event", "transfer.recon", "outcome", "failure", "reason", f.ex.Type, "check", f.ex.Check,
			"business_date", f.ex.BusinessDate.Format(time.DateOnly), "run_id", f.ex.RunID, "transfer_id", f.ex.TransferID,
			"mom_value", f.ex.MOMValue, "external_value", f.ex.ExternalValue, "parked", len(cs) > 0}
		if state != "" {
			attrs = append(attrs, "state", string(state))
		}
		if f.ex.BankMiddleware != "" {
			attrs = append(attrs, "bank_middleware", f.ex.BankMiddleware, "rail", f.ex.Rail, "attempt_no", f.ex.AttemptNo)
		}
		level(ctx, "reconciliation exception", attrs...)
	}
	return created, nil
}

// totals fills the day's counts: transfers, amount, matched and mismatched,
// overall and by the current attempt's bank middleware and rail.
func (r *Reconciler) totals(ctx context.Context, rep *ReconReport, transfers []repository.Transfer, fs []finding) error {
	bad := map[string]bool{}
	for _, f := range fs {
		bad[f.ex.TransferID] = true
	}
	ids := make([]string, len(transfers))
	for i, t := range transfers {
		ids[i] = t.ID
	}
	current, err := r.store.CurrentAttempts(ctx, ids)
	if err != nil {
		return err
	}
	routes := map[[2]string]*RouteTotals{}
	for _, t := range transfers {
		key := [2]string{"-", "-"}
		if a, ok := current[t.ID]; ok {
			key = [2]string{a.BankMiddleware, a.Rail}
		}
		rt := routes[key]
		if rt == nil {
			rt = &RouteTotals{BankMiddleware: key[0], Rail: key[1]}
			routes[key] = rt
		}
		rep.Transfers++
		rep.Amount += t.Amount
		rt.Transfers++
		rt.Amount += t.Amount
		if bad[t.ID] {
			rep.Mismatched++
			rt.Mismatched++
		} else {
			rep.Matched++
			rt.Matched++
		}
	}
	rep.ByRoute = make([]RouteTotals, 0, len(routes))
	for _, rt := range routes {
		rep.ByRoute = append(rep.ByRoute, *rt)
	}
	sort.Slice(rep.ByRoute, func(i, j int) bool {
		a, b := rep.ByRoute[i], rep.ByRoute[j]
		return a.BankMiddleware < b.BankMiddleware || (a.BankMiddleware == b.BankMiddleware && a.Rail < b.Rail)
	})
	return nil
}
