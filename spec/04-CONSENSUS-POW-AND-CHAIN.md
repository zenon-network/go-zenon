# 04 — Proof-of-Work, Dynamic Plasma, Consensus (`GoRandV1` & Narwhal/Tusk Seam), Chain, Genesis & Wallet

This document specifies Layers 3, 4, 5, and 7 (`internal/pow`, `internal/chain`, `internal/consensus`, `internal/genesis`, and `internal/wallet`) in complete mathematical and state-transition detail, including all 607 `GoRandV1` constants and the Narwhal & Tusk consensus upgrade mapping.

---

## 1. Proof-of-Work & Dynamic Plasma (`internal/pow`)

### 1.1 AccountBlock PoW Digest, Unsigned Target & Legacy Signed Target (PR #346)

- **Constants**: `NonceSize = 8`, `PoWDifficultyPerPlasma = 1,500`.
- **Preimage & Digest**:
  1. `dataHash = SHA3-256(block.Address[0..20] || block.PreviousHash[0..32])` (52 bytes $\to$ 32 bytes).
  2. `powDigest = SHA3-256(block.Nonce[0..8] || dataHash[0..32])` (40 bytes $\to$ 32 bytes).
  3. Interpret `powDigest[0..8]` as unsigned 64-bit little-endian integer $V = \operatorname{le\_u64}(\text{powDigest}[0..8]) \in [0, 2^{64}-1]$.
- **Standard Unsigned Threshold (`GetTargetByDifficulty(D)` — Mempool, Mining & Post-`DynamicPlasmaSpork`)**:
  $$T_{\text{unsigned}}(D) = \begin{cases} 0 & \text{if } D = 0 \\ \left(2^{64} - \left\lfloor \dfrac{2^{64}}{D} \right\rfloor\right) \bmod 2^{64} & \text{if } D \ge 1 \end{cases}$$
  - Using pure Go `math/bits.Div64`: for $D = 0$ or $D = 1$, $T = 0$; for $D \ge 2$, compute `q, _ := bits.Div64(1, 0, D)` and return `0 - q` (wrapping `uint64` subtraction $= 2^{64} - q$).
- **Legacy Pre-`DynamicPlasmaSpork` Signed Threshold (`GetTargetByDifficultyLegacy(D)` — PR #346)**:
  Used **only** when verifying an in-momentum `AccountBlock` (`strictPoW == false`) with $D \ge 2^{63}$ whose `MomentumAcknowledged` does **not** have `DynamicPlasmaSpork` active:
  - Let $d_s = \operatorname{int64}(D)$ be the two's-complement signed interpretation of $D$:
    - For $0 \le D < 2^{63}$: $T_{\text{legacy}}(D) = T_{\text{unsigned}}(D)$.
    - For $D \ge 2^{63}$ ($d_s < 0$, magnitude $m = \operatorname{uint64}(-d_s) = 2^{64} - D \in [1, 2^{63}]$):
      - If $m = 1$ ($D = 2^{64}-1$, $d_s = -1$): $\operatorname{trunc}(2^{64}/(-1)) = -2^{64} \implies 2^{64} - (-2^{64}) = 2^{65} \equiv \mathbf{0} \pmod{2^{64}}$ (**every nonce passes!**).
      - For $2 \le m \le 2^{63}$: `q, _ := bits.Div64(1, 0, m)` gives $|\operatorname{trunc}(2^{64}/d_s)| = q \in [2, 2^{63}]$, so $2^{64} - (-q) \equiv \mathbf{q} \pmod{2^{64}}$!
      - *Test vectors*: $D = 2^{63} \mapsto T_{\text{legacy}} = \mathbf{2}$; $D = 2^{64}-2 \mapsto T_{\text{legacy}} = \mathbf{2^{63}}$; $D = 2^{64}-1 \mapsto T_{\text{legacy}} = \mathbf{0}$.
- **Acceptance Rule**: Valid iff $V \ge T(D)$. When `block.Difficulty == 0`, note that `CheckPoWNonce` returns `true` for any nonce (`T(0) = 0`), *(Note: confirm whether `block.Nonce` must be zero or if any 8-byte nonce is valid when `Difficulty == 0`: in `verifier/account_block.go`, `pow()` returns `nil` immediately when `block.Difficulty == 0` without inspecting `block.Nonce`, though `Nonce` is hashed into `AccountBlock.Hash`!)*.

---

### 1.2 Plasma Tiers, Caps & Dynamic Plasma Control Law

#### 1.2.1 Era-Gated Constants (`Pre-DynamicPlasmaSpork` vs. `Post-DynamicPlasmaSpork`)

| Parameter | Pre-`DynamicPlasmaSpork` | Post-`DynamicPlasmaSpork` |
|---|---|---|
| `AccountBlockBasePlasma` | `21,000` | `21,000` |
| `ABByteDataPlasma` | `68` (user-to-user send only) | `68` (user-to-user send AND embedded send bytes past 4B selector) |
| `EmbeddedSimplePlasma` / `WResponse` / `WDoubleResponse` | `52,500` / `73,500` / `94,500` | `52,500` / `73,500` / `94,500` |
| `CostPerFusionUnit` / `PlasmaPerFusionUnit` | `100,000,000` ($1\text{ QSR}$) / `2,100` | `100,000,000` ($1\text{ QSR}$) / `2,100` |
| `FuseMinAmount` / `FuseExpiration` | `1,000,000,000` ($10\text{ QSR}$) / **`3,600` momentums** ($10\text{ h}$) | `1,000,000,000` ($10\text{ QSR}$) / **`3,600` momentums** |
| `MaxDataLength` | `16,384` (checked on user-to-user send only) | `16,384` (all user sends; user receives must have empty `Data`) |
| `MaxFusionUnitsPerAccount` | `5,000` | `100,000,000` |
| `MaxFusionPlasmaForAccount` | `10,500,000` | `210,000,000,000` |
| `MaxFusedAmountForAccount` | `500,000,000,000` ($5{,}000\text{ QSR}$) | `10,000,000,000,000,000` ($10^8\text{ QSR}$) |
| `MaxPoWPlasmaForAccountBlock` | `94,500` | `210,000,000,000` |
| `MaxPlasmaForAccountBlock` | `10,500,000` | `210,000,000,000` |
| `MaxDifficultyForAccountBlock` | `141,750,000` | `315,000,000,000,000` |

#### 1.2.2 Dynamic Plasma Pricing, Attribution & Next-Price Equations (`Version = 2`)
Let parent momentum $M_p$ supply active prices $(P_F, P_W) = (M_p.\text{NextFusionPrice}, M_p.\text{NextWorkPrice})$ when $M_p.\text{Version} \ge 2$, else $(1{,}000, 1{,}000)$ (`MinResourcePrice = PriceScaleFactor = 1,000`). Let `PlasmaVariables` stored at `[0x03]` in `PlasmaContract` (or defaults if unset) be:
- `MaxBasePlasmaInMomentum` (default `4,200,000`, bounds `[210,000 .. 2,100,000,000]`)
- `FusedPlasmaTarget` (default `1,050,000`, bounds `[1 .. MaxBasePlasmaInMomentum]`)
- `PowPlasmaTarget` (default `1,050,000`, bounds `[1 .. MaxBasePlasmaInMomentum - FusedPlasmaTarget]`)
- `MaxPriceChangePercent` (default `10`, bounds `[1 .. 100]`)
- `PriceChangeDenominator` (default `20`, bounds `[1 .. 100]`)
- *(Non-Alphanet Named Throughput Profiles for `--plasma-profile` / `devnet-keygen` / `plasma-setvars`, rejected on mainnet `ChainId == 1`)*: `default` (`4.2M / 1.05M / 1.05M`, `10%`, `20`), `flat` (`25.2M / 21M / 1.05M`, `10%`, `20`), `stress` (`25.2M / 10.5M / 1.05M`, `10%`, `20`), and `high` (`84M / 42M / 2.1M`, `10%`, `20`).

For a user block $b$ with canonical base plasma $B$, fused plasma $F = b.\text{FusedPlasma}$, and PoW plasma $W = \min(210{,}000{,}000{,}000,\; \lfloor b.\text{Difficulty} / 1{,}500 \rfloor)$ (all intermediate products in exact `Uint256` arithmetic):
1. **Price Value**: $\operatorname{priceValue}(b) = F \cdot P_W + W \cdot P_F$.
2. **Minimum Price (`ValidPrice`)** — note integer truncation of `21,000 * P_F / 1,000` **before** multiplying by $P_W \cdot B$:
   $$\operatorname{ValidPrice}(b) \iff \operatorname{priceValue}(b) \cdot 21{,}000 \ge \left\lfloor \frac{21{,}000 \cdot P_F}{1{,}000} \right\rfloor \cdot P_W \cdot B$$
3. **Priority Comparator (`HigherPrice(a, b)`)**: Compare $R_a = \operatorname{priceValue}(a) \cdot B_b$ vs. $R_b = \operatorname{priceValue}(b) \cdot B_a$ (`>` wins; `==` `ErrBlockPriceSame`; `<` `ErrBlockPriceWorse`).
4. **Base Plasma Attribution (`ComputeBasePlasma(b)`)**:
   - Embedded block: $(0, 0)$.
   - $b.\text{Difficulty} == 0$: $(B, 0)$.
   - $b.\text{FusedPlasma} == 0$: $(0, B)$.
   - Mixed ($b.\text{Difficulty} > 0 \land b.\text{FusedPlasma} > 0$): let $f = F \cdot P_W$, $p = W \cdot P_F$, $B_F = \lfloor \frac{f \cdot B}{f + p} \rfloor$, $B_W = B - B_F$; output $(B_F, B_W)$.
5. **Next-Price Control Law (`NextResourcePrice(P, U, T)`)**:
   - If $U == T$: $P_{\text{next}} = P$.
   - Else using **Euclidean floor division $\operatorname{FloorDiv}$ toward $-\infty$**:
     $$n_1 = \operatorname{FloorDiv}\!\big((U - T) \cdot P,\; T\big), \qquad \Delta = \operatorname{FloorDiv}\!\big(n_1,\; \text{PriceChangeDenominator}\big)$$
     $$P_1 = P + \Delta, \qquad P_{\min} = \left\lfloor \frac{P \cdot (100 - \text{MaxPriceChangePercent})}{100} \right\rfloor, \qquad P_{\max} = \left\lfloor \frac{P \cdot (100 + \text{MaxPriceChangePercent})}{100} \right\rfloor$$
     $$P_{\text{next}} = \max\!\Big(1{,}000,\; \min\!\big(\max(P_1, P_{\min}),\; P_{\max}\big)\Big)$$
     *(64-bit Carry Saturation, `0.0.11` Hardening)*: `NextResourcePrice` evaluates intermediate products in 256-bit arithmetic and saturates at `math.MaxUint64` if `P_next` carries past 64 bits instead of wrapping modulo $2^{64}$.

---

## 2. Consensus Engine: Legacy DPoS v1, Complete `GoRandV1` & Narwhal/Tusk Seam (`internal/consensus`)

### 2.1 Tickers, Proof-Time & `GetMomentumBeforeTime`
- **Alphanet Cadence**: `BlockTime = 10s`, `NodeCount = 30`, `RandCount = 15`, `ElectionTick = 300s` (`10 * 30`), `EpochDuration = 86,400s` (`288` election ticks per epoch). Both `internal/consensus/election` and `internal/vm/contracts/abi_common.EpochTicker` share the single unified `election.Ticker` implementation (`GenesisTimestampSec` MUST be `>= 0`; negative genesis timestamps are rejected at node startup and ticker construction).
- **Tick Mapping** (relative to $T_0 = \text{GenesisTimestampSec}$):
  - For $t < T_0$: return `ErrElectionBeforeGenesis`.
  - $\text{tick}(t) = \lfloor (t - T_0) / \Delta \rfloor$, spanning $[S_{\text{tick}}, E_{\text{tick}}) = [T_0 + \text{tick}\cdot\Delta,\; T_0 + (\text{tick}+1)\cdot\Delta)$.
  - Slot $k \in \{0..29\}$ has `StartTime` $= S_{\text{tick}} + 10k$ and `EndTime` $= S_{\text{tick}} + 10(k+1)$.
- **Proof-Time (`genProofTime`)**:
  $$\operatorname{genProofTime}(\text{tick}) = \begin{cases} T_0 + 1 & \text{if } \text{tick} \in \{0, 1\} \\ T_0 + (\text{tick} - 1) \cdot 300 & \text{if } \text{tick} \ge 2 \end{cases}$$
- **`GetMomentumBeforeTime(t)`**: Returns the canonical momentum $M_h$ in the queried `MomentumStore` with the **maximum height $h \ge 1$ satisfying $M_h.\text{TimestampUnix} < t$** (strictly `<`! Returns `nil` if $M_1.\text{TimestampUnix} \ge t$).
  - *`go-zenon-v1` Optimization*: Backed by a contiguous in-memory `[]uint64` timestamp array indexed by height ($1.4\text{M heights} = 11.2\text{ MB}$), resolving in $O(\log H)$ RAM probes with **0 disk reads**.

---

### 2.2 Pillar Delegation Weights & Deterministic Ordering
At `proofStore = GetMomentumStore(proofBlock.Identifier())`:
1. Active pillars: all `PillarInfo` in `PillarContract` (`prefix 0x01`) with `RevokeTime == 0`, initialized with `Weight = 0`.
2. For each `DelegationInfo(Name, Backer)` (`prefix 0x04`): if `Name` is an active pillar, add `proofStore.GetZnnBalance(Backer)` (`MomentumStore` key `[0x08] || Backer[20]`) to that pillar's `Weight`.
   - *`go-zenon-v1` Optimization*: Maintained incrementally in $O(1)$ per block by `DelegationIndex` (verified against full-scan by Bend Suite `elections_index`!).
3. **`SortPDByWeight(a, b)`**:
   $$a \prec b \iff (a.\text{Weight} > b.\text{Weight}) \;\lor\; (a.\text{Weight} == b.\text{Weight} \land a.\text{Name} <_{\text{byte}} b.\text{Name})$$

---

### 2.3 Complete Hand-Rolled `GoRandV1` Specification & All 607 `RNG_COOKED` Constants

To guarantee bit-exact Pillar election schedules across all future Go toolchain versions without calling stdlib `math/rand`, `internal/consensus/gorand` implements Go 1's Mitchell–Reeds 607-tap lagged Fibonacci generator directly:

#### 2.3.1 State & Exact Step Equations
- Constants: `RNG_LEN = 607`, `RNG_TAP = 273`, `RNG_MASK = (1 << 63) - 1`, `INT32_MAX = (1 << 31) - 1 = 2147483647`.
- **`seedrand(x int32) int32`**:
  `const A = 48271; const Q = 44488; const R = 3399`
  `hi := x / Q; lo := x % Q; next := A*lo - R*hi; if next < 0 { next += 2147483647 }; return next`.
- **`NewGoRand(seed int64) *GoRand`**:
  1. `tap = 0`, `feed = 607 - 273 = 334`.
  2. `seed = seed % 2147483647; if seed < 0 { seed += 2147483647 }; if seed == 0 { seed = 89482311 }`.
  3. `x := int32(seed)`. For `i := -20; i < 607; i++`:
     - `x = seedrand(x)`
     - If `i >= 0`:
       - `u := int64(x) << 40`
       - `x = seedrand(x); u ^= int64(x) << 20`
       - `x = seedrand(x); u ^= int64(x)`
       - `u ^= RNG_COOKED[i]`
       - `vec[i] = u`
- **Generation Methods**:
  - `Uint64() uint64`:
    `tap--; if tap < 0 { tap += 607 }; feed--; if feed < 0 { feed += 607 }; x := vec[feed] + vec[tap]; vec[feed] = x; return uint64(x)`
  - `Int63() int64`: `return int64(Uint64() & ((1 << 63) - 1))`
  - `Int31() int32`: `return int32(Int63() >> 32)`
  - `Int31n(n int32) int32`:
    - If `n&(n-1) == 0`: `return Int31() & (n - 1)` *(power-of-2 fast path — **consumes 1 tap even when `n == 1`!**)*
    - `max := int32((1 << 31) - 1 - (1<<31)%uint32(n)); v := Int31(); for v > max { v = Int31() }; return v % n`
  - `Int63n(n int64) int64`: analogous using `Int63()` and `(1<<63) - 1 - (1<<63)%uint64(n)`.
  - `Intn(n int) int`: if `n <= (1<<31)-1`, `return int(Int31n(int32(n)))`, else `return int(Int63n(int64(n)))`.
  - **`Perm(n int) []int`**:
    `m := make([]int, n)`
    `for i := 0; i < n; i++ { j := Intn(i + 1); m[i] = m[j]; m[j] = i }`
    `return m`
    *(CRITICAL: At `i = 0`, `Intn(1)` calls `Int31n(1)` which calls `Int31()`, advancing `tap` and `feed` once! Skipping `i = 0` produces completely wrong permutations!)*

#### 2.3.2 Complete 607-Element `RNG_COOKED` Array (`[607]int64`)
```go
var RNG_COOKED = [607]int64{
	-4181792142133755926, -4576982950128230565, 1395769623340756751, 5333664234075297259,
	-6347679516498800754, 9033628115061424579, 7143218595135194537, 4812947590706362721,
	7937252194349799378, 5307299880338848416, 8209348851763925077, -7107630437535961764,
	4593015457530856296, 8140875735541888011, -5903942795589686782, -603556388664454774,
	-7496297993371156308, 113108499721038619, 4569519971459345583, -4160538177779461077,
	-6835753265595711384, -6507240692498089696, 6559392774825876886, 7650093201692370310,
	7684323884043752161, -8965504200858744418, -2629915517445760644, 271327514973697897,
	-6433985589514657524, 1065192797246149621, 3344507881999356393, -4763574095074709175,
	7465081662728599889, 1014950805555097187, -4773931307508785033, -5742262670416273165,
	2418672789110888383, 5796562887576294778, 4484266064449540171, 3738982361971787048,
	-4699774852342421385, 10530508058128498, -589538253572429690, -6598062107225984180,
	8660405965245884302, 10162832508971942, -2682657355892958417, 7031802312784620857,
	6240911277345944669, 831864355460801054, -1218937899312622917, 2116287251661052151,
	2202309800992166967, 9161020366945053561, 4069299552407763864, 4936383537992622449,
	457351505131524928, -8881176990926596454, -6375600354038175299, -7155351920868399290,
	4368649989588021065, 887231587095185257, -3659780529968199312, -2407146836602825512,
	5616972787034086048, -751562733459939242, 1686575021641186857, -5177887698780513806,
	-4979215821652996885, -1375154703071198421, 5632136521049761902, -8390088894796940536,
	-193645528485698615, -5979788902190688516, -4907000935050298721, -285522056888777828,
	-2776431630044341707, 1679342092332374735, 6050638460742422078, -2229851317345194226,
	-1582494184340482199, 5881353426285907985, 812786550756860885, 4541845584483343330,
	-6497901820577766722, 4980675660146853729, -4012602956251539747, -329088717864244987,
	-2896929232104691526, 1495812843684243920, -2153620458055647789, 7370257291860230865,
	-2466442761497833547, 4706794511633873654, -1398851569026877145, 8549875090542453214,
	-9189721207376179652, -7894453601103453165, 7297902601803624459, 1011190183918857495,
	-6985347000036920864, 5147159997473910359, -8326859945294252826, 2659470849286379941,
	6097729358393448602, -7491646050550022124, -5117116194870963097, -896216826133240300,
	-745860416168701406, 5803876044675762232, -787954255994554146, -3234519180203704564,
	-4507534739750823898, -1657200065590290694, 505808562678895611, -4153273856159712438,
	-8381261370078904295, 572156825025677802, 1791881013492340891, 3393267094866038768,
	-5444650186382539299, 2352769483186201278, -7930912453007408350, -325464993179687389,
	-3441562999710612272, -6489413242825283295, 5092019688680754699, -227247482082248967,
	4234737173186232084, 5027558287275472836, 4635198586344772304, -536033143587636457,
	5907508150730407386, -8438615781380831356, 972392927514829904, -3801314342046600696,
	-4064951393885491917, -174840358296132583, 2407211146698877100, -1640089820333676239,
	3940796514530962282, -5882197405809569433, 3095313889586102949, -1818050141166537098,
	5832080132947175283, 7890064875145919662, 8184139210799583195, -8073512175445549678,
	-7758774793014564506, -4581724029666783935, 3516491885471466898, -8267083515063118116,
	6657089965014657519, 5220884358887979358, 1796677326474620641, 5340761970648932916,
	1147977171614181568, 5066037465548252321, 2574765911837859848, 1085848279845204775,
	-5873264506986385449, 6116438694366558490, 2107701075971293812, -7420077970933506541,
	2469478054175558874, -1855128755834809824, -5431463669011098282, -9038325065738319171,
	-6966276280341336160, 7217693971077460129, -8314322083775271549, 7196649268545224266,
	-3585711691453906209, -5267827091426810625, 8057528650917418961, -5084103596553648165,
	-2601445448341207749, -7850010900052094367, 6527366231383600011, 3507654575162700890,
	9202058512774729859, 1954818376891585542, -2582991129724600103, 8299563319178235687,
	-5321504681635821435, 7046310742295574065, -2376176645520785576, -7650733936335907755,
	8850422670118399721, 3631909142291992901, 5158881091950831288, -6340413719511654215,
	4763258931815816403, 6280052734341785344, -4979582628649810958, 2043464728020827976,
	-2678071570832690343, 4562580375758598164, 5495451168795427352, -7485059175264624713,
	553004618757816492, 6895160632757959823, -989748114590090637, 7139506338801360852,
	-672480814466784139, 5535668688139305547, 2430933853350256242, -3821430778991574732,
	-1063731997747047009, -3065878205254005442, 7632066283658143750, 6308328381617103346,
	3681878764086140361, 3289686137190109749, 6587997200611086848, 244714774258135476,
	-5143583659437639708, 8090302575944624335, 2945117363431356361, -8359047641006034763,
	3009039260312620700, -793344576772241777, 401084700045993341, -1968749590416080887,
	4707864159563588614, -3583123505891281857, -3240864324164777915, -5908273794572565703,
	-3719524458082857382, -5281400669679581926, 8118566580304798074, 3839261274019871296,
	7062410411742090847, -8481991033874568140, 6027994129690250817, -6725542042704711878,
	-2971981702428546974, -7854441788951256975, 8809096399316380241, 6492004350391900708,
	2462145737463489636, -8818543617934476634, -5070345602623085213, -8961586321599299868,
	-3758656652254704451, -8630661632476012791, 6764129236657751224, -709716318315418359,
	-3403028373052861600, -8838073512170985897, -3999237033416576341, -2920240395515973663,
	-2073249475545404416, 368107899140673753, -6108185202296464250, -6307735683270494757,
	4782583894627718279, 6718292300699989587, 8387085186914375220, 3387513132024756289,
	4654329375432538231, -292704475491394206, -3848998599978456535, 7623042350483453954,
	7725442901813263321, 9186225467561587250, -5132344747257272453, -6865740430362196008,
	2530936820058611833, 1636551876240043639, -3658707362519810009, 1452244145334316253,
	-7161729655835084979, -7943791770359481772, 9108481583171221009, -3200093350120725999,
	5007630032676973346, 2153168792952589781, 6720334534964750538, -3181825545719981703,
	3433922409283786309, 2285479922797300912, 3110614940896576130, -2856812446131932915,
	-3804580617188639299, 7163298419643543757, 4891138053923696990, 580618510277907015,
	1684034065251686769, 4429514767357295841, -8893025458299325803, -8103734041042601133,
	7177515271653460134, 4589042248470800257, -1530083407795771245, 143607045258444228,
	246994305896273627, -8356954712051676521, 6473547110565816071, 3092379936208876896,
	2058427839513754051, -4089587328327907870, 8785882556301281247, -3074039370013608197,
	-637529855400303673, 6137678347805511274, -7152924852417805802, 5708223427705576541,
	-3223714144396531304, 4358391411789012426, 325123008708389849, 6837621693887290924,
	4843721905315627004, -3212720814705499393, -3825019837890901156, 4602025990114250980,
	1044646352569048800, 9106614159853161675, -8394115921626182539, -4304087667751778808,
	2681532557646850893, 3681559472488511871, -3915372517896561773, -2889241648411946534,
	-6564663803938238204, -8060058171802589521, 581945337509520675, 3648778920718647903,
	-4799698790548231394, -7602572252857820065, 220828013409515943, -1072987336855386047,
	4287360518296753003, -4633371852008891965, 5513660857261085186, -2258542936462001533,
	-8744380348503999773, 8746140185685648781, 228500091334420247, 1356187007457302238,
	3019253992034194581, 3152601605678500003, -8793219284148773595, 5559581553696971176,
	4916432985369275664, -8559797105120221417, -5802598197927043732, 2868348622579915573,
	-7224052902810357288, -5894682518218493085, 2587672709781371173, -7706116723325376475,
	3092343956317362483, -5561119517847711700, 972445599196498113, -1558506600978816441,
	1708913533482282562, -2305554874185907314, -6005743014309462908, -6653329009633068701,
	-483583197311151195, 2488075924621352812, -4529369641467339140, -4663743555056261452,
	2997203966153298104, 1282559373026354493, 240113143146674385, 8665713329246516443,
	628141331766346752, -4651421219668005332, -7750560848702540400, 7596648026010355826,
	-3132152619100351065, 7834161864828164065, 7103445518877254909, 4390861237357459201,
	-4780718172614204074, -319889632007444440, 622261699494173647, -3186110786557562560,
	-8718967088789066690, -1948156510637662747, -8212195255998774408, -7028621931231314745,
	2623071828615234808, -4066058308780939700, -5484966924888173764, -6683604512778046238,
	-6756087640505506466, 5256026990536851868, 7841086888628396109, 6640857538655893162,
	-8021284697816458310, -7109857044414059830, -1689021141511844405, -4298087301956291063,
	-4077748265377282003, -998231156719803476, 2719520354384050532, 9132346697815513771,
	4332154495710163773, -2085582442760428892, 6994721091344268833, -2556143461985726874,
	-8567931991128098309, 59934747298466858, -3098398008776739403, -265597256199410390,
	2332206071942466437, -7522315324568406181, 3154897383618636503, -7585605855467168281,
	-6762850759087199275, 197309393502684135, -8579694182469508493, 2543179307861934850,
	4350769010207485119, -4468719947444108136, -7207776534213261296, -1224312577878317200,
	4287946071480840813, 8362686366770308971, 6486469209321732151, -5605644191012979782,
	-1669018511020473564, 4450022655153542367, -7618176296641240059, -3896357471549267421,
	-4596796223304447488, -6531150016257070659, -8982326463137525940, -4125325062227681798,
	-1306489741394045544, -8338554946557245229, 5329160409530630596, 7790979528857726136,
	4955070238059373407, -4304834761432101506, -6215295852904371179, 3007769226071157901,
	-6753025801236972788, 8928702772696731736, 7856187920214445904, -4748497451462800923,
	7900176660600710914, -7082800908938549136, -6797926979589575837, -6737316883512927978,
	4186670094382025798, 1883939007446035042, -414705992779907823, 3734134241178479257,
	4065968871360089196, 6953124200385847784, -7917685222115876751, -7585632937840318161,
	-5567246375906782599, -5256612402221608788, 3106378204088556331, -2894472214076325998,
	4565385105440252958, 1979884289539493806, -6891578849933910383, 3783206694208922581,
	8464961209802336085, 2843963751609577687, 3030678195484896323, -4429654462759003204,
	4459239494808162889, 402587895800087237, 8057891408711167515, 4541888170938985079,
	1042662272908816815, -3666068979732206850, 2647678726283249984, 2144477441549833761,
	-3417019821499388721, -2105601033380872185, 5916597177708541638, -8760774321402454447,
	8833658097025758785, 5970273481425315300, 563813119381731307, -6455022486202078793,
	1598828206250873866, -4016978389451217698, -2988328551145513985, -6071154634840136312,
	8469693267274066490, 125672920241807416, -3912292412830714870, -2559617104544284221,
	-486523741806024092, -4735332261862713930, 5923302823487327109, -9082480245771672572,
	-1808429243461201518, 7990420780896957397, 4317817392807076702, 3625184369705367340,
	-6482649271566653105, -3480272027152017464, -3225473396345736649, -368878695502291645,
	-3981164001421868007, -8522033136963788610, 7609280429197514109, 3020985755112334161,
	-2572049329799262942, 2635195723621160615, 5144520864246028816, -8188285521126945980,
	1567242097116389047, 8172389260191636581, -2885551685425483535, -7060359469858316883,
	-6480181133964513127, -7317004403633452381, 6011544915663598137, 5932255307352610768,
	2241128460406315459, -8327867140638080220, 3094483003111372717, 4583857460292963101,
	9079887171656594975, -384082854924064405, -3460631649611717935, 4225072055348026230,
	-7385151438465742745, 3801620336801580414, -399845416774701952, -7446754431269675473,
	7899055018877642622, 5421679761463003041, 5521102963086275121, -4975092593295409910,
	8735487530905098534, -7462844945281082830, -2080886987197029914, -1000715163927557685,
	-4253840471931071485, -5828896094657903328, 6424174453260338141, 359248545074932887,
	-5949720754023045210, -2426265837057637212, 3030918217665093212, -9077771202237461772,
	-3186796180789149575, 740416251634527158, -2142944401404840226, 6951781370868335478,
	399922722363687927, -8928469722407522623, -1378421100515597285, -8343051178220066766,
	-3030716356046100229, -8811767350470065420, 9026808440365124461, 6440783557497587732,
	4615674634722404292, 539897290441580544, 2096238225866883852, 8751955639408182687,
	-7316147128802486205, 7381039757301768559, 6157238513393239656, -1473377804940618233,
	8629571604380892756, 5280433031239081479, 7101611890139813254, 2479018537985767835,
	7169176924412769570, -1281305539061572506, -7865612307799218120, 2278447439451174845,
	3625338785743880657, 6477479539006708521, 8976185375579272206, -3712000482142939688,
	1326024180520890843, 7537449876596048829, 5464680203499696154, 3189671183162196045,
	6346751753565857109, -8982212049534145501, -6127578587196093755, -245039190118465649,
	-6320577374581628592, 7208698530190629697, 7276901792339343736, -7490986807540332668,
	4133292154170828382, 2918308698224194548, -7703910638917631350, -3929437324238184044,
	-4300543082831323144, -6344160503358350167, 5896236396443472108, -758328221503023383,
	-1894351639983151068, -307900319840287220, -6278469401177312761, -2171292963361310674,
	8382142935188824023, 9103922860780351547, 4152330101494654406,
}
```

---

### 2.4 `SelectProducers`, `PeriodPoints`, `CompoundPoints` & `VerifyMomentumProducer`

1. **`SelectProducers(delegations, proofBlock)`**:
   - Let $P = |\text{delegations}|$. If $P == 0$: error `ErrNoActivePillars`.
   - `seed = int64(proofBlock.Height)`.
   - **`filterByWeight`**: If $P \le 30$: `groupA = delegations`, `groupB = []`; else sort `delegations` via `SortPDByWeight`, `groupA = delegations[:30]`, `groupB = delegations[30:]`.
   - **`filterRandom`**: Sort `groupA` via `SortPDByWeight`; sort `groupB` via `SortPDByWeight`.
     - If `len(groupA) != 30` ($P < 30$): while `len(result) < 30`, create a **new** `NewGoRand(seed)` on each outer iteration, compute `arr = r.Perm(len(groupA))`, append `groupA[arr[k]]` for all $k$, then slice `result = result[:30]`.
     - Else (`len(groupA) == 30`):
       - `topIndex = NewGoRand(seed).Perm(30)`.
       - Append `groupA[topIndex[0..15]]` to `result` (`topTotal = 30 - 15 = 15`).
       - Append unselected `groupA[topIndex[15..30]]` to the **tail of `groupB` without re-sorting `groupB`!**
       - `randomIndex = NewGoRand(seed + 1).Perm(len(groupB))[:15]`.
       - Append `groupB[randomIndex[0..15]]` to `result`.
   - **`shuffleOrder`**: `perm = NewGoRand(seed).Perm(30)`; `producers[k] = result[perm[k]].Producing` for $k = 0..29$.
   - Persist `ElectionData{Producers, Delegations}` in `consensus` DB under **`[0x0a] || proofBlock.Hash[32]`**.
2. **`PeriodPoints` (`[0x00] || be_u64(tick)`)**:
   - `endBlock = GetMomentumBeforeTime(E_tick)`; `PrevHash = endBlock.Hash`, `EndHash = endBlock.Hash`.
   - Query `blocks = GetMomentumsByRange([S_tick, E_tick))` excluding height 1 (genesis momentum) from tick 0 content so `[0x00] || be_u64(0)` always has `PrevHash = genesisHash` (never `ZeroHash`) and genesis does not increment `FactualNum`. If `len(blocks) > 0`: `PrevHash = blocks[0].PreviousHash`, `EndHash = blocks[last].Hash`; increment `FactualNum` for each block's producer pillar name.
   - Increment `ExpectedNum` for each of the 30 elected slot producers; set each active pillar's `Weight = delegation.Weight`, `TotalWeight = sum(Weight)`.
   - Persist **only** when `isFinishedAt(store, tick)` (`frontier.Timestamp >= E_tick`); invalidate & overwrite if `finished && dbPoint.EndHash != endBlock.Hash`.
3. **`CompoundPoints` / Epoch Points (`[0x01] || be_u64(epoch)`)**:
   - Walk period ticks **backwards** $i = 288(\text{epoch}+1) - 1$ down to $288 \cdot \text{epoch}$:
     - Skip `nil` tail period points while `numPresent == 0`; for each present period point, increment `numPresent`, assert `p.EndHash == result.PrevHash`, set `result.PrevHash = p.PrevHash`, and sum `ExpectedNum`, `FactualNum`, and `Weight` (accumulating 288-tick `Weight` sums in arbitrary-precision `*big.Int` in both `CompoundPoints` and `GetPillarDelegationsByEpoch` before dividing so sums $> 2^{256}-1$ never wrap modulo $2^{256}$).
   - Divide each pillar's accumulated `Weight` by `numPresent` using **truncated division `TruncDiv`** (`Quo`) and recompute `TotalWeight = sum(p.Weight)`.
   - Serve from DB **only** when `finished == true && dbPoint.EndHash == endBlock.Hash`.
4. **`VerifySeal(parent, m)` / `VerifyMomentumProducer(m)` / `VerifyMomentumProducerAt(frontierHH, m)`**:
   - Resolve election for `tick(m.Timestamp)` against `parent` / `frontierHH` (mapping `ErrElectionBeforeGenesis` on `m.Timestamp <= parent.Timestamp` defects before `GenesisTimestampSec` only after verifier ordering, or wrapping unexpected pre-genesis parent state as fatal `vmerr.InternalError`); accept iff `m.Timestamp` **equals** `StartTime` ($S_{\text{tick}} + 10k$) of a slot whose `Producer == PubKeyToAddress(m.PublicKey)`.

---

### 2.5 Future Consensus Upgrade Mapping: Narwhal & Tusk (`internal/consensus/engine` Seam)

*(Do NOT implement Narwhal & Tusk in v1.0; implement the clean-room engine seam in `internal/consensus/engine/seam.go` specified in [02-ARCHITECTURE-AND-SECURITY.md §5](./02-ARCHITECTURE-AND-SECURITY.md) so the following mapping slots in cleanly under a future `ConsensusV2Spork`.)*

1. **Committee & Stake Mapping**:
   - At each 300-second Zenon period tick (or 24h epoch), `CommitteeSet` derives the active $N = 30$ (or $3f+1$, e.g. $N = 31 \implies f = 10$) validators and voting weights directly from `DelegationIndex` at `proofBlock`, using the Pillar's existing Ed25519 `BlockProducingAddress` keypair (or optional BLS12-381 aggregate key registered via a Pillar extension method).
2. **Narwhal Mempool Layer (`MempoolDisseminator` over `/znn/narwhal/worker/1` & `/znn/narwhal/primary/1`)**:
   - Each validator worker batches verified `AccountBlockTransaction`s (user sends/receives + deterministic `ContractReceive`s) into `BatchDigest` payloads, gossips batches to peers, and forms round-$r$ `VertexHeader{Author, Round, PayloadDigests, Parents: >= 2f+1 Round-(r-1) Certificates}`.
   - Peers sign valid headers to form `Certificate`s ($2f+1$ stake weight), guaranteeing data availability **before** ordering and decoupling mempool throughput from consensus latency.
3. **Tusk Zero-Overhead Asynchronous Ordering (`OrderingFinalizer`)**:
   - Even rounds $2k$ propose DAG vertices; odd rounds $2k+1$ elect a deterministic/shared-coin wave leader $L_k$ over the local DAG.
   - Whenever $\ge f+1$ round-$(2k+1)$ vertices reference $L_k$, Tusk causally orders $L_k$'s uncommitted causal history `SubDag` deterministically **with zero extra consensus messages**.
4. **Canonical `DetailedMomentum` Synthesis (Zero Downstream Impact!)**:
   - `SubDagSynthesizer` deduplicates `AccountBlock`s across the committed `SubDag` (preserving per-address gap-free height contiguity and `ContentSelector` Dynamic Plasma budgets), executes `Supervisor` + `MomentumVM`, synthesizes a canonical `Momentum` (`Height = prev.Height + 1`, `Timestamp = max(prev.Timestamp + 1, medianCertTime)`, `Data = SubDagCommitProof`), and feeds `MomentumPool`.
   - `EpochPointTracker` maps Narwhal certificate participation $\to$ `(ExpectedNum, FactualNum)` in `ConsensusPointProto` so `PillarContract` rewards (`50%` momentum / `24%` delegation) require **zero contract storage changes**, and `FinalityWatermark` sets `MaxReorgDepth() = 0` on finalized heights!

---

## 3. Chain State, Mailbox, Pools, `ChainCache`, Genesis & Wallet (`internal/chain`, `internal/genesis`, `internal/wallet`)

### 3.1 Mailbox & Embedded FIFO Sequencer
- **Confirming Send $S$** (`UserSend` or `ContractSend`) in momentum $H_m$:
  1. Recipient `ToAddress` mailbox writes `[0x04] || S.Hash -> be_u64(1)` and `[0x05] || S.Hash -> be_u64(1)`.
  2. If `IsEmbeddedAddress(S.ToAddress)`: read `k = numInserted` (`[0x07]`, default `0`), increment `next = k + 1`, write `[0x08] || be_u64(next) -> S.Header().Proto()` (canonical 1-indexed sequencer slots `1..N`), and write `[0x07] -> be_u64(next)`. `SequencerFront(cursor)` reads `[0x08] || be_u64(cursor + 1)` and `SequencerPopFront` advances the `[0x07]` cursor (`0 -> 1 -> ... -> N`).
- **Confirming Non-Genesis Receive $R$** (`UserReceive` or `ContractReceive` for send $S$):
  1. Sender `S.Address` mailbox writes `[0x06] || S.Hash -> R.Header().Proto()`.
  2. Recipient `R.Address` mailbox **deletes** `[0x05] || S.Hash`.

### 3.2 `AccountPool`, `MomentumPool` & `ChainCache`
- **`AccountPool`**:
  - `MaxUncommittedBlocksPerAccount = 500` (fast-forward user blocks only; embedded & `ForceAdd` exempt).
  - **Zero-Alloc Read Misses**: Read queries (`GetPatch`, `GetAccountStore`, `GetFrontierAccountStore`, `GetUncommittedAccountBlocksByAddress`) **never** insert into `managers` and read directly from an allocation-free `StableAccountView` over the atomic `FrontierView` snapshot (fixing both `175f305` and `e67e01e`'s `NewMemDBManager` read-miss allocations!).
  - **Uncommitted Fork Tie-Break**: Higher Dynamic Plasma `HigherPrice` (or pre-DP `TotalPlasma / BasePlasma`), ties broken by **strictly smaller 32-byte `Hash`** (`bytes.Compare(a.Hash, b.Hash) < 0`). Embedded contract blocks with `ChangesHash != ZeroHash` are immutable against non-forced uncommitted forks (`ErrEmbeddedBlockImmutable`, formally verified by Bend Law 14; authoritative replacement uses `ForceAdd`).
  - **1-Step Gossip Dynamic Plasma Price Grace**: Post-`DynamicPlasmaSpork`, P2P `TxMsg` gossip admission may supply a 1-step parent-momentum price grace (`parent.NextFusionPrice`, `parent.NextWorkPrice`) for **Case-1** non-fork user-block appends so in-flight gossip racing a single rising-price momentum boundary is not permanently dropped; **Case-2** fork replacement priority and RPC / local admission remain strictly at the frontier `(pF, pW)` (momentum consensus rules `ContentSelector` and `VerifyMomentum` remain strictly frontier-only).
  - **Stalled Uncommitted User-Block TTL (Post-DP)**: Post-`DynamicPlasmaSpork`, each non-embedded account tracks `headSinceHeight` (and per-entry `admittedAtHeight`); on canonical momentum commits (single-block and coalesced batches), `MomentumPool` prunes any non-embedded account whose uncommitted head has made no progress for `>= DefaultUncommittedUserBlockTTL` (`360` momentums, configurable via `AccountPoolConfig.UncommittedUserBlockTTL` / `node.Options.UncommittedUserBlockTTL`, `< 0` disables; embedded accounts exempt). Confirming the head or replacing it with a frontier-price-valid Case-2 block advances `headSinceHeight` (underpriced Case-2 replacements cannot extend TTL); `earliestExpiryHeight` provides a lock-free O(1) commit fast path, and `DeleteAccountBlock` callbacks are deferred outside `L1`/`opMu`.
  - **Reorg Admission Fence (`LUP-196`)**: During side-chain rollback + replay (`BeginReorg` $\to$ `AbortReorg`/`FinishReorg`), external `AddAccountBlocks` calls are fenced (`ErrReorgInProgress`) so gossip and RPC transactions cannot interleave against intermediate rewound frontiers.
  - **Authoritative Byte Replacement (`ForceAdd`)**: If an uncommitted block with the same `(Hash, Height)` has `!EqualBytes(incoming)` (e.g. differing `Signature`/`PublicKey`/`ChangesHash`), pop higher uncommitted blocks, replace with `incoming`, and replay higher blocks.
- **`MomentumPool` & `MomentumStore` (`momentum_store{,_blocks,_patch,_state}.go`)**:
  - Enforces `GotAllActiveSporksImplemented(height)` on every commit (including genesis height `1`, pre-commit before publishing to `NomStore`): if any spork with `Activated && EnforcementHeight <= height` is absent from `ImplementedSporksMap` (8 known sporks), rejects the commit fail-closed without transiently publishing heights `>= enforcementHeight`.
  - **Tentative Finality Deferral (`BeginTentativeImport` / `EndTentativeImport`)**: Defers monotonic `FinalityWatermark` promotion while speculative multi-chunk batch imports or side-chain reorg replays are in flight, promoting finality only once the tentative import commits cleanly (so failed speculative batches can always roll back cleanly).
- **`ChainCache`**:
  - **`rollbackCacheSize = 100` momentums** (`PreserveEmptyValues = true`).
  - Lookup `findValue(prefix)`: reverse-iterates `prefix` from `Last()` until `be_u64(key[len-8:]) <= targetHeight`.
  - Pruning `pruneAccountCache(addr, ackHeight)`: deletes entries `< ackHeight` **except the single newest entry $\le \text{ackHeight}$**.
  - Startup `Init()`: rolls back up to `100` steps to find common ancestor with `nom` (or wipes & rebuilds from height `1` if divergence `> 100`), backfills forward patches, and runs `Compact()` **once** at the end if `backfilled > 0` (PR #344).

### 3.3 Genesis (`Alphanet` Height-1 Momentum `9e204601d1b7b1427fe12bc82622e610d8a6ad43c40abf020eb66e538bb8eeb0`)
- Validates all `CheckGenesis` supply/conservation invariants (all 6 config sections `PlasmaConfig`, `PillarConfig`, `TokenConfig`, `SporkConfig`, `SwapConfig`, and `GenesisBlocks` non-nil plus explicit `SporkAddress != nil`, fusions $\ge 10\text{ QSR}$ & multiples of $1\text{ QSR}$, pillars $= 15{,}000\text{ ZNN}$, `PlasmaContract` QSR == $\sum\text{fusions}$ and `0` non-QSR balances, `PillarContract` ZNN == $\sum\text{pillars}$ and `0` non-ZNN balances, `SwapContract` ZNN/QSR == `0`, other embedded contract genesis balances forbidden except allowed ZTS rules, every ZTS `totalSupply` == $\sum\text{GenesisBlocks}$) plus defensive genesis-file guards (rejecting negative `GenesisTimestampSec`, zero owner/beneficiary/pillar/delegation addresses, empty pillar/delegation names, duplicate producing addresses/backers/swap/spork/legacy/token IDs, `totalSupply > maxSupply`, and trailing JSON tokens).
- `ParseGenesisJSON` accepts canonical numeric JSON amounts, `"LegacyEntries"`/`"pillarCount"`, `"withdrawHeight"`/`"beneficiaryAddress"`, and object-form `GenesisBlocks: {"Blocks": [...]}` (plus compatibility aliases for quoted decimal amounts, bare-array `GenesisBlocks`, `"LegacyPillars"`/`"NumPillars"`, and `"ExpirationHeight"`/`"Beneficiary"`); `MarshalGenesisJSON` emits canonical numeric JSON amounts, `"LegacyEntries"`/`"pillarCount"`, `"withdrawHeight"`/`"beneficiaryAddress"`, and object-form `GenesisBlocks: {"Blocks": [...]}`.
- `BuildGenesis` constructs deterministic `BlockTypeGenesisReceive = 1` account blocks and state patches directly for `PillarContract`, `TokenContract`, `PlasmaContract`, `SwapContract`, `SporkContract`, and remaining `GenesisBlocks` addresses, sorts `MomentumContent` by 60-byte `AccountHeader.Bytes()`, and binds `"genesis-spork-address"` (`[0x6d] || "genesis-spork-address" -> addr[20]`) **before** committing height-1 so any reopen of a non-empty `nom` DB missing `"genesis-spork-address"` fails closed with `ErrMissingGenesisSporkAddress` (and any mismatch fails closed with `ErrSporkAddressMismatch`).

### 3.4 Wallet (`internal/wallet`)
- `BIP-39` (16B or 32B entropy, empty passphrase `""`, zeroizable `[]byte` `PBKDF2SHA512`) $\to$ `SLIP-0010` (`"ed25519 seed"`, hardened path `m/44'/73404'/i'`, `maxSearchIndex = 128`) $\to$ `Argon2id` (`t=1, m=65536, p=4, keyLen=32, salt=16B`, followed immediately by `debug.FreeOSMemory()`) + `AES-256-GCM` (`nonce=12B`, `aad="zenon"`, encrypting raw entropy bytes) $\to$ atomic `.keyfile-*.tmp` (`0600` + `fsync` + `rename` + `dir.Sync()`).
