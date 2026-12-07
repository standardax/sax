package runfiles

// VendorLedgerFile is the run folder's vendor spend across runs.
const VendorLedgerFile = "vendor-spend.json"

// VendorLedger is VendorLedgerFile: the vendor spend of the folder's runs, in total and by case,
// and by case the 2xx answers whose cost couldn't be counted (Uncounted, rec.Record.VendorUncounted):
// with any, the spend is more than counted by an unknown amount, and the budgets it counts
// toward can't be checked.
type VendorLedger struct {
	SchemaVersion int                `json:"schema_version"`      // results.SchemaVersion
	TotalUSD      float64            `json:"vendor_usd"`          // the total spent
	Cases         map[string]float64 `json:"cases"`               // by case ID, its runs' spend
	Uncounted     map[string]int     `json:"uncounted,omitempty"` // by case ID, the 2xx answers whose cost couldn't be counted
}
