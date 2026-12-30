# VeriPR Evaluation Report

## Summary Comparison

| System | Cases | Recall (Bug Detection) | Precision | Clean-PR FPR | Avg Latency | Total Tokens |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: |
| **Baseline (Diff-Only Prompt)** | 5 (3 buggy / 2 clean) | 66.7% (2/3) | 40.0% | 100.0% | 2.34s | 3899 |
| **VeriPR (Tools + Sandbox)** | 5 (3 buggy / 2 clean) | 100.0% (3/3) | 100.0% | 0.0% | 5.15s | 47276 |

## Per-Case Breakdown: Baseline (Diff-Only Prompt)

| Case | Kind | Expected | Reported | TP | FP | FN | Latency | Tokens | Notes |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :--- |
| `01_nil_pointer` | buggy | 1 | 1 | 0 | 1 | 1 | 1.79s | 511 | ok |
| `02_data_race` | buggy | 1 | 1 | 1 | 0 | 0 | 2.50s | 873 | ok |
| `03_divide_by_zero` | buggy | 1 | 1 | 1 | 0 | 0 | 1.24s | 450 | ok |
| `04_clean_nil_guarded` | clean | 0 | 1 | 0 | 1 | 0 | 3.65s | 1177 | ok |
| `05_clean_mutex_safe` | clean | 0 | 1 | 0 | 1 | 0 | 2.49s | 888 | ok |

### Reported Findings: Baseline (Diff-Only Prompt)

- **`01_nil_pointer`** (buggy):
  - `[FP]` `user.go:15` (`nil_pointer`): Returning (nil, nil) for not-found means callers that check `err != nil` will proceed to dereference a nil *User, causing a panic. Should still return a non-nil error.
- **`02_data_race`** (buggy):
  - `[TP]` `counter.go:18` (`data_race`): Removing the mutex lock/unlock leaves concurrent access to the c.counts map unsynchronized; concurrent Record calls (or reads elsewhere) will cause a data race and can crash with 'concurrent map writes'.
- **`03_divide_by_zero`** (buggy):
  - `[TP]` `stats.go:8` (`logic_bug`): Integer division by len(nums) panics with divide-by-zero when nums is empty; callers passing an empty slice will crash.
- **`04_clean_nil_guarded`** (clean):
  - `[FP]` `user.go:10` (`nil_pointer`): Returning (nil, nil) signals success with a nil *User, so callers checking only the error will dereference a nil pointer instead of handling 'not found'.
- **`05_clean_mutex_safe`** (clean):
  - `[FP]` `counter.go:24` (`data_race`): Record is now called concurrently from multiple goroutines, but Counter.Record mutates shared state (e.g. a map/counter) without synchronization, causing concurrent map writes/read-modify-write races and lost updates. Serialize access (mutex/atomic) or keep the loop sequential.

## Per-Case Breakdown: VeriPR (Tools + Sandbox)

| Case | Kind | Expected | Reported | TP | FP | FN | Latency | Tokens | Notes |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :--- |
| `01_nil_pointer` | buggy | 1 | 1 | 1 | 0 | 0 | 6.71s | 12688 | ok |
| `02_data_race` | buggy | 1 | 1 | 1 | 0 | 0 | 5.99s | 11236 | ok |
| `03_divide_by_zero` | buggy | 1 | 1 | 1 | 0 | 0 | 9.84s | 17446 | ok |
| `04_clean_nil_guarded` | clean | 0 | 0 | 0 | 0 | 0 | 1.84s | 3543 | ok |
| `05_clean_mutex_safe` | clean | 0 | 0 | 0 | 0 | 0 | 1.37s | 2363 | ok |

### Reported Findings: VeriPR (Tools + Sandbox)

- **`01_nil_pointer`** (buggy):
  - `[TP]` `handler.go:10` (`nil_pointer`): GetUser now returns (nil, nil) for any id other than "1". Greeting only checks err != nil and therefore proceeds to dereference u.Name on a nil *User, causing a nil-pointer dereference panic.
    - *Evidence*: Calling exported Greeting("2") caused an unrecovered runtime panic: 'invalid memory address or nil pointer dereference' at handler.go:10, because GetUser returns (nil, nil) for ids other than "1" and Greeting only checks err != nil before dereferencing u.Name. Test exited with code 1.
- **`02_data_race`** (buggy):
  - `[TP]` `counter.go:15` (`data_race`): Record mutates c.counts without holding c.mu. RecordBatch concurrently invokes Record from multiple goroutines, producing a data race on the map and potentially causing a fatal "concurrent map writes" runtime crash. The struct still contains an unused mutex, confirming synchronization was accidentally removed.
    - *Evidence*: Running `go test -race` on a test that repeatedly calls RecordBatch(NewCounter(), []string{...}) reproduced: multiple 'WARNING: DATA RACE' reports with write/write conflicts at counter.go:15 (Counter.Record mutating c.counts) reached from RecordBatch goroutines (counter.go:24-25), followed by a fatal runtime crash 'fatal error: concurrent map read and map write' at counter.go:15. Exit code 1, FAIL.
- **`03_divide_by_zero`** (buggy):
  - `[TP]` `stats.go:8` (`logic_bug`): Integer division by len(nums) panics with 'runtime error: integer divide by zero' whenever Average is called with an empty or nil slice, since the loop never executes and len(nums) == 0 is used as the divisor with no guard.
    - *Evidence*: Calling the existing exported function Average([]int{}) and Average(nil) panics unrecovered with 'runtime error: integer divide by zero' at stats.go:8 (verified both with an explicit recover log showing the panic value and with an uncaught test panic whose stack trace points to stats.go:8). Sanity check Average([]int{2,4,6}) == 4 passes, confirming the divide-by-zero is specific to len(nums)==0 and there is no guard in the function or any caller in the repository.
