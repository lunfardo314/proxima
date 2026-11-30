# Proxima Inflation Model

> **LIVE** — The two components of inflation: chain and branch. The user-facing half was
> rewritten onto the docs site on 2026-08-25 (`overview/2-tokens-and-supply.md` for the
> economics, `overview/4-transactions.md` for the mechanics); `overview/incentives.md`,
> the destination this document used to name, no longer exists. What stays here is the
> arithmetic, the closed forms, the overflow analysis and the emulation tool — none of
> which belongs on a public page.
>
> **Two errors in this document reached the docs site before being caught** (both fixed
> here 2026-08-25, and flagged inline where they occurred): $M_0$ was said to derive from
> `InitialSupply`, and the multi-step identity read as though a transition could claim
> many slots at once. Verify against `ledger/def/inflation.easyfl` and
> `ledger/def/chain.easyfl` before quoting anything here.

> Math is written for MathJax (`$…$`, `$$…$$`). Renders on the docs site; GitHub's
> plain markdown view will show the raw TeX.

## Two Components of Inflation

Proxima inflation consists of two independent components:

### Chain Inflation
Rewards for holders of chained accounts. Deterministic, proportional to the token balance.

Formula per slot:

$$\text{chainInflationOneSlot}(A,s)=\frac{A}{M_0+s}$$

where $A$ is the token amount and

$$M_0=\text{minimumInflatableAmount0}=\frac{\text{constTargetBaseSupply}}{\text{constSlotInflationBase}}.$$

With default parameters, $M_0 = 10^{15}/(33\times 10^{6}) = 30{,}303{,}030$.

**It is the target base supply, not `InitialSupply`** (corrected 2026-08-25; this document
said `InitialSupply` and was wrong). Since the fair-launch split, `InitialSupply` is the 6%
genesis mint — six per cent of `constTargetBaseSupply` — so recomputing $M_0$ from it gives
an answer wrong by a factor of ~17. `inflation.easyfl` states the reason: anchoring on the target
base supply keeps the dust threshold invariant to the genesis/mining split.

Chain inflation rate starts at ~10.16% APR and slowly decreases over time as the supply grows
relative to $M_0$. The decline is gradual: ~9.2% at year 1, ~8.5% at year 2, ~7.7% at year 3.

### Branch Inflation Bonus

> **Additive, a hard constraint from library upgrade 9** (`kb/dag_semantics.md` D10): the bonus is paid on the branch's sequencer output **in addition to** that output's one slot of chain inflation, never instead of it. Until upgrade 9 the ledger paid it instead (`_expectedInflationAmount`), against the two-component model of this document.
The bonus minted by a branch on its sequencer output. Its upper bound
(`branchInflationBonusBase`) is a **flat constant from genesis**:
`constBranchInflationBonusBaseTail = 5,000,000` per slot. There is no bootstrap period.
At the bound, its APR starts at ~1.5% and declines purely as the supply grows (~0.3% after 30 years).

**From library upgrade 7 (slot 283000) the sequencer chooses it**, anywhere from 1 mote to the
bound, sealed by a commitment on its chain predecessor and revealed in the branch
(`kb/library_upgrade7.md`). Before it, the bonus was a VRF draw in [1, bound] the ledger
recomputed exactly. Branches tied on coverage are ordered by σ·u − B (σ = 10 PROX, u the
branch's VRF output as a fraction), so asking less raises the chance to win: with N competing
sequencers the bonus settles near σ / N, about 0.36 PROX at N = 28, not at the bound. Everything
below that takes the bonus at the bound is therefore an **upper bound** from upgrade 7 on: the
realized bonus is set by competition, not by the ledger.

The earlier declining schedule — 65,000,000 (5M×13) at genesis, decreasing 5M/month down to
the 5M tail over the first year — was removed (breaking ledger change, 2026-06-14). The
helper constants `constSlotsPerMonth` and `constBranchInflationBonusBaseGenesisSlopeMonths`
and the function `branchInflationBonusBaseSchedule` were deleted with it.

### Combined Rate

Flat branch base → no genesis spike; total inflation starts ~11.9% and declines
monotonically as supply grows (upper-bound projection):

| Year | Chain APR | Branch APR | Total APR |
|------|-----------|------------|-----------|
| 0  | ~10.4% | ~1.6% | ~11.9% |
| 5  | ~6.9%  | ~1.0% | ~7.9%  |
| 10 | ~5.1%  | ~0.7% | ~5.8%  |
| 20 | ~3.4%  | ~0.4% | ~3.9%  |
| 29 | ~2.6%  | ~0.3% | ~2.9%  |

## Key Mathematical Property

The chain inflation formula has an exact multi-step property:

$$\text{chainInflationMultiStep}(A,s,N)=\frac{N\,A}{M_0+s}$$

Each slot produces exactly $A/(M_0+s)$ of chain inflation regardless of intermediate
compounding. After $k$ slots the amount is $A\,(M_0+s+k)/(M_0+s)$, and

$$\frac{A\,(M_0+s+k)}{(M_0+s)\,(M_0+s+k)}=\frac{A}{M_0+s},$$

so the per-slot inflation is constant. Key identity:

$$A+\frac{N A}{M_0+s}\;=\;(A+I)+\frac{(N-1)(A+I)}{M_0+s+1},\qquad I=\frac{A}{M_0+s}.$$

The final inflated amount is independent of step decomposition.

This allows computing inflation over arbitrarily large periods (months, years) in O(1)
without iterating slot by slot ($O(1)$ rather than $O(N)$).

**`chainInflationMultiStep` is a projection, not what a transition may claim.** Read
carelessly, the identity above suggests a chain can sit idle for N slots and mint N slots'
worth in one transition. It cannot. `_expectedInflationAmount` in `chain.easyfl` computes
the amount from the *predecessor's* slot and yields exactly **one slot's worth per
transition** — and zero when successor and predecessor share a slot. Elapsed slots are not
banked: a chain untouched for 100 slots earns one slot's worth when it finally moves, and
the other 99 are never minted. To collect $N$ deltas the chain must be moved through $N$
slots, a step at a time.

That is the incentive the design exists to create — a chain that is not moving contributes
nothing to coverage, so there is nothing to pay it for. The multi-step form is used for
*projections*: delegation advances (`lock_delegate.easyfl` `requiredInflationAdvance`,
`lock_delegate_util.go`), `ensure.easyfl`, and `proxi util inflation`. (Warning added
2026-08-25 after this document's phrasing produced a wrong claim on the docs site.)

## Branch Inflation Closed-Form

When the branch bonus $B$ is constant over a segment, the slot-by-slot recurrence

$$\text{supply}_{k+1}=\text{supply}_k\cdot\frac{M_0+s+k+1}{M_0+s+k}+B$$

has the exact solution

$$\text{supply}_S=A\cdot\frac{M_0+s+S}{M_0+s}+B\,(M_0+s+S)\,\ln\!\left(\frac{M_0+s+S}{M_0+s}\right).$$

The total inflation for the segment is:
- Chain inflation: $\dfrac{N A}{M_0+s}$ — exact, via EasyFL.
- Branch inflation: $B\,(M_0+s+S)\,\ln\!\left(\dfrac{M_0+s+S}{M_0+s}\right)$ — closed form,
  accounting for chain compounding of the branch bonuses.

The branch bonus base is now constant for all slots, so a step never straddles a bonus
change; `computeStepInfl` still splits at bonus-change boundaries generically, but
`findNextBonusChangeSlot` returns the step end immediately (single segment per step).

Verified: step $=1$ against step $=30$ days over 60 days gives a relative error of
$6\times10^{-8}\%$ — 640K tokens out of $10^{15}$, pure integer rounding.

## EasyFL Definitions

All inflation formulas are defined in `ledger/def/inflation.easyfl`:

- `constSlotInflationBase`: 33,000,000 — maximum one-slot inflation of the total initial supply
- `minimumInflatableAmount0`: $M_0=\text{constTargetBaseSupply}/\text{constSlotInflationBase}=30{,}303{,}030$
  (**not** `InitialSupply`, which is 6% of it — see above)
- `chainInflationOneSlot(amount, slot)`: $\text{amount}/(M_0+\text{slot})$
- `chainInflationMultiStep(amount, slot, nSlots)`: $\text{nSlots}\times\text{chainInflationOneSlot}(\text{amount},\text{slot})$
- `branchInflationBonusBase(slot)`: upper bound of branch bonus — flat `constBranchInflationBonusBaseTail` for all slots (`evalArg1($0, ...)` ignores the slot)
- `constBranchInflationBonusBaseTail`: 5,000,000

Go wrappers in `ledger/inflation_fun.go`:
- `lib.ChainInflationMultiStep(amount, inSlot, forSlots)` — evaluates EasyFL, returns uint64
- `lib.ChainInflationOneSlot(amount, inSlot)` — calls ChainInflationMultiStep with forSlots=1
- `lib.BranchInflationBonusBase(slot)` — returns max bonus for the slot

## CLI Tools

### `proxi util inflation`

Point calculator for chain inflation on a specific amount.

```bash
proxi util inflation <amount> [<n_slots>] [<start_slot>]
```

Requires a running node (uses `InitLedgerFromNode`).

Example: inflation on 1 billion tokens for 1000 slots starting at slot 0:
```bash
proxi util inflation 1000000000 1000 0
```

### `proxi util inflation_emulation`

Slot-by-slot emulation of supply growth, with a per-year table and two PNG charts.
Does not require a running node (uses default ledger parameters).

```bash
proxi util inflation_emulation [<years, default 10>]
```

Flags:
- `--dir`: directory the charts are written to (default `.internal`, which is gitignored)
- `--pace`: mean mining pace in slots per transit (default 4.7, the observed testnet figure)
- `--seed`: seed of the random draws, so a run reproduces (default 1)
- `--no-charts`: print the summary without writing charts

Supply is tracked as three pools, each carrying the chain inflation its own balance
earned, so they add up to the supply exactly:

| Pool | Contents |
|------|----------|
| bootstrap capital | the genesis supply and the inflation on it |
| branch bonus | the per-slot bonuses and the inflation on them |
| mined | the fair-launch emission and the inflation on it |

Charts:
- `supply.png` — the three pools stacked in PROX, months on the x axis
- `supply_shares.png` — the same pools stacked to 100% of supply, which is where the
  dilution of the bootstrap capital is visible
- `inflation_rate.png` — realized year-over-year supply growth, mining included, on a log
  y axis (the first year runs two orders of magnitude above the steady state)

Assumptions, printed in the run header:
- chain inflation on the whole supply every slot — an upper bound, since only chained
  outputs earn it; coverage bounds are ignored
- the branch bonus pays **the base every slot**: an upper bound from library upgrade 7, where
  the sequencers choose the bonus and it settles near σ / N (see the branch bonus section). Before
  it: the VRF drew uniformly in [1, base] per
  sequencer, but the bonus is a tie-break between branches competing to commit the slot,
  so what gets recorded is the winning draw, which sits just under the base. (Changed
  2026-08-25. The emulation previously took a single uniform draw, i.e. half the base,
  which understated the branch pool roughly twofold — over 30 years, 858M PROX against
  the ~600M the old model gave, and a 30-year supply of 4.62B against ~4.2B. The
  year-over-year rate barely moved, since the branch pool is a small share of a
  multi-billion supply.)
- mining pace is a shifted exponential with the given mean and the ledger's minimum pace
  as its floor, and stops when the mintable budget R_init is exhausted

The per-slot chain inflation is computed in Go rather than through the EasyFL evaluator,
which at tens of millions of slots would take hours; `checkChainInflationFormula` pins the
inlined formula to `ChainInflationOneSlot` at startup.

## Overflow Analysis: uint64 Supply Limit

Token amounts are stored as `uint64`. The practical question is how long before the supply
approaches $2^{63}\approx 9.22\times10^{18}$, the signed-interpretation boundary.

**Closed form.** With a constant inflow $r$ per slot on top of chain inflation, the supply
obeys $A'=A/(M_0+s)+r$, whose solution over a segment is

$$A(s_2)=(M_0+s_2)\left[\frac{A(s_1)}{M_0+s_1}+r\,\ln\!\left(\frac{M_0+s_2}{M_0+s_1}\right)\right].$$

Take $r=B$ (the branch bonus) after emission ends, and $r=B+R_{\text{init}}/S_{\text{mine}}$
during it.
This reproduces the per-slot emulation to within 0.03% at years 10 and 30.

Two conventions for $B$ give two answers, and both are quoted here because the difference
is a factor of two in the dominant long-run term:

| $B$ per slot | Meaning | $2^{63}$ reached at |
|--------------|---------|---------------------|
| $5\times10^{6}$ (the base) | the largest bonus the VRF can draw. **The realistic figure** — see below | **~40,000 years** |
| $2.5\times10^{6}$ | the mean of a *single* uniform draw in $[1,\text{base}]$. Naive; not what the ledger records | **~57,000 years** |

**Before library upgrade 7, the realized bonus sat just below the base, not at half of it**
(corrected 2026-08-25). From upgrade 7 the sequencers choose it and it settles far below the base
(σ / N), so both rows of the table are upper bounds and the overflow horizon only moves further out.
A single draw averages half the base, but a single draw is not what gets paid. The bonus
exists to **break ties** between branches competing to commit the same slot: the branch
that drew more is worth more to build on, so it is the one the network converges on. What
ends up recorded is therefore the *winning* draw — the maximum over the competing
sequencers — which concentrates near the top of the range and rises towards it as the
number of active sequencers grows. The branches that drew poorly are precisely the ones
that lose.

Use the $5\times10^{6}$ row. The $2.5\times10^{6}$ row is kept only to show what the naive
reading costs.

Mined emission barely moves either figure: $R_{\text{init}}=9.4\times10^{14}$ motes is 0.5%
of the supply at the slot limit, though it dominates the first year.

**The binding limit is the slot counter, not the amount.** Slots are `uint32` and every
value is valid, so the last representable slot is $2^{32}-1=4{,}294{,}967{,}295$, about
**1,395 years**. At that slot the supply is $\approx 1.88\times10^{17}$ motes — 188 billion
PROX, or **2% of $2^{63}$** — leaving $49\times$ headroom.

**Conclusion**: `uint64` overflow is not a concern, and not by a small margin — the ledger's
own time representation is exhausted roughly $40\times$ sooner than the amount range.
Reaching $2^{63}$ would require both a wider slot and tens of thousands of years.

### Source Code

| File | Purpose |
|------|---------|
| `ledger/def/inflation.easyfl` | EasyFL inflation formulas (on-chain rules) |
| `ledger/inflation_fun.go` | Go wrappers for EasyFL inflation functions |
| `proxi/util_cmd/inflation.go` | `proxi util inflation` CLI command |
| `proxi/util_cmd/inflation_emulation.go` | `proxi util inflation_emulation` CLI command + chart |
