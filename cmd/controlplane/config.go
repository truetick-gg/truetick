package main

import (
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"time"

	"gopkg.in/yaml.v3"

	"mchost/internal/assistant"
	"mchost/internal/lifecycle"
	"mchost/internal/serverstats"
)

type duration struct{ time.Duration }

func (d *duration) UnmarshalYAML(n *yaml.Node) error {
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return err
	}
	d.Duration = v
	return nil
}

type config struct {
	Listen             string   `yaml:"listen"`
	GRPCListen         string   `yaml:"grpcListen"`
	RESTListen         string   `yaml:"restListen"`
	IdleTimeout        duration `yaml:"idleTimeout"`
	StartTimeout       duration `yaml:"startTimeout"`
	StartTimeoutModded duration `yaml:"startTimeoutModded"`
	PollInterval       duration `yaml:"pollInterval"`
	MOTD               string   `yaml:"motd"`
	MeterInterval      duration `yaml:"meterInterval"`
	RatePerGBHourUSD   float64  `yaml:"ratePerGbHourUsd"`
	// FlatRatePerGBMonthUSD is the flat (24/7) plan price in USD per GB-month,
	// charged daily as ramGB × rate / 30 (ADR-0012: $3). 0/absent defaults to 3.0
	// so existing configs keep working; negative is rejected.
	FlatRatePerGBMonthUSD float64 `yaml:"flatRatePerGbMonthUsd"`
	// MaxDiscountBps caps AdminSetAccountDiscount (partner discount, ADR-0076),
	// in basis points. 0/absent defaults to 5000 (50 % — the sponsorship
	// policy); -1 disables discounts entirely; > 10000 is rejected. A higher
	// cap is a deliberate config + deploy, never a panel action: 100 % off
	// would be the free credit this feature replaces.
	MaxDiscountBps     int   `yaml:"maxDiscountBps"`
	SignupCreditMicros int64 `yaml:"signupCreditMicros"`
	// Referral loop (activation): refereeBonus is credited to an invited account
	// on email-verify; refererReward is credited to the inviter when the invitee
	// makes a first real top-up >= referralMinTopUpMicros. maxPerReferrer caps how
	// many completed referrals one account can earn from. All µ$; 0/absent -> default.
	ReferralRefereeBonusMicros  int64 `yaml:"referralRefereeBonusMicros"`
	ReferralRefererRewardMicros int64 `yaml:"referralRefererRewardMicros"`
	ReferralMinTopUpMicros      int64 `yaml:"referralMinTopUpMicros"`
	ReferralMaxPerReferrer      int   `yaml:"referralMaxPerReferrer"`
	// FreeGrantHours is the monthly free-tier awake-hour grant per account
	// (free tier, spec §5a). 0/absent defaults to 20; negative is rejected.
	FreeGrantHours int `yaml:"freeGrantHours"`
	// Contribution configures the "credits for contributions" program (spec
	// 2026-08-28-earn-credits-design.md).
	Contribution ContributionConfig `yaml:"contribution"`
	// Assistant configures the in-panel AI assistant (ADR-0099).
	Assistant AssistantConfig `yaml:"assistant"`
	// LowBalanceMicros switches the owner's low-balance warning (email, and a
	// Discord DM when linked): -1 turns it off, anything else leaves it on.
	// The warning goes by runway — under 24 h, then under 2 h of balance at the
	// rate the running servers spend it (internal/billing/runway.go), each once
	// per projected run-out day — not by this amount, which is no longer a
	// threshold.
	// 0/absent defaults to 500000 (on).
	LowBalanceMicros          int64    `yaml:"lowBalanceMicros"`
	StatsInterval             duration `yaml:"statsInterval"`
	ReconcileInterval         duration `yaml:"reconcileInterval"`
	EmailVerificationRequired bool     `yaml:"emailVerificationRequired"`
	PublicBaseURL             string   `yaml:"publicBaseUrl"`
	// QuotaSweepInterval is how often the disk-quota sweep runs (ADR-0020 Layer 3).
	// 0/absent defaults to 10m.
	QuotaSweepInterval duration `yaml:"quotaSweepInterval"`
	// ModCheckInterval is how often the plugin-verdict revalidator
	// (internal/modcheck) sweeps the fleet re-earning install verdicts
	// (spec 2026-08-23-plugin-install-validity, Task 6). 0/absent defaults to
	// 1h in the loop itself: upstream release channels change slowly, and a
	// version change gets its own server revalidated immediately regardless
	// (see api.Service.SetOnModVerdictsInvalidated) rather than waiting on
	// this cadence.
	ModCheckInterval duration `yaml:"modCheckInterval"`
	// ModSkipEnabled drops install-fatal plugin/mod entries
	// (store.InstallableMods) from the container env at provision time,
	// instead of letting itzg abort container init on them before Java
	// starts (Task 7, spec 2026-08-23-plugin-install-validity). Read once at
	// startup into cluster.SetSkipFatalMods, which both
	// cluster.SpecFromStore (what control sends an agent) and
	// provision.Provisioner.Spec (the control node's own local servers)
	// filter by — see cluster.SkipFatalModsEnabled's doc for why the alert
	// copy (cmd/controlplane's modVerdictAlertText) reads the SAME flag
	// instead of a second one. Default false: with it false nothing is
	// filtered and behaviour is unchanged from before this flag existed.
	ModSkipEnabled bool `yaml:"modSkipEnabled"`
	// ServerRenameOwnerEnabled opens RenameServer to account owners (ADR-0083).
	// Platform admins may always rename; this switch exists so the feature can
	// ship dark and be opened after a live QA on an agent node. Default false.
	ServerRenameOwnerEnabled bool `yaml:"serverRenameOwnerEnabled"`
	// NodeID identifies this box's node row in the nodes table (ADR-0027 Phase A).
	// Default "na-1". Must match a row inserted by UpsertNode on startup.
	NodeID string `yaml:"nodeId"`
	// Region is the geographic region label for this node (ADR-0027). Default "na".
	Region string `yaml:"region"`
	// PublicHost is the DNS suffix used for server hostnames on this node
	// (e.g. "na.truetick.gg"). Empty = fall back to r.Hostname (legacy behaviour).
	PublicHost string `yaml:"publicHost"`
	// PublicIP is the node's public IPv4, stored in the nodes table for reference.
	// Empty is fine for dev.
	PublicIP string `yaml:"publicIp"`
	// Domain is the public game domain used to derive server hostnames in templates
	// (e.g. "truetick.gg"). Empty = bare-label hostnames.
	Domain string `yaml:"domain"`
	// CloudflareZoneID / CloudflareAPIToken enable per-server DNS records for
	// region-less hostnames (<id>.<domain>). Token scope: Zone.DNS:Edit on the
	// truetick.gg zone. Region-less <id>.<domain> addressing activates ONLY when
	// all three of domain + cloudflareZoneId + cloudflareApiToken are set (see
	// RegionlessHostnames()); with either credential empty the feature stays
	// inert — servers keep the legacy per-node hostname and no DNS records are
	// managed (the Noop client is wired but never asked to write). Like
	// dataPlane.rconPassword and
	// dataPlane.database.adminDsn, this is a box-local secret that lives directly
	// in the gitignored config.yaml/config.prod.yaml (see .gitignore) — this repo
	// has no config-field env-override mechanism (secrets shared across compose
	// services, e.g. PADDLE_API_KEY/MCHOST_API_KEY/SMTP_*, are read straight from
	// os.Getenv in main.go with no YAML-backed field at all instead).
	CloudflareZoneID   string `yaml:"cloudflareZoneId"`
	CloudflareAPIToken string `yaml:"cloudflareApiToken"`
	// Mode selects the operating mode of this binary. "control" (default) runs the
	// full control-plane (API, billing, proxy). "agent" runs the data-plane agent
	// that takes orders from a remote control node over mTLS gRPC (ADR-0027 Phase B).
	// "edge" runs the standalone MC proxy that forwards player connections to the
	// nearest agent and ships live-session snapshots to the control node.
	Mode string `yaml:"mode"`
	// EdgeListen is the loopback addr the data-plane process (control/agent) serves
	// EdgeService on for the local edge proxy. Default 127.0.0.1:9092.
	EdgeListen string `yaml:"edgeListen"`
	// EdgeEndpoint is the addr the edge process dials to reach the node's EdgeService.
	// Required in edge mode. Default 127.0.0.1:9092.
	EdgeEndpoint string `yaml:"edgeEndpoint"`
	// SessionReportInterval is how often the edge ships live-session snapshots to
	// the control node. Default 4s.
	SessionReportInterval duration `yaml:"sessionReportInterval"`
	// WakeRateMax bounds COLD wakes (sleeping→running) per client IP within
	// WakeRateWindow, blunting wake-bomb / capacity-exhaustion (ADR-0033 layer B).
	// Generous by default so a shared NAT waking its own servers is unaffected;
	// it stops a single IP cold-waking many distinct servers. 0 → default (30);
	// negative → disabled.
	WakeRateMax    int      `yaml:"wakeRateMax"`
	WakeRateWindow duration `yaml:"wakeRateWindow"`
	// NetworkPortBindIPs is the set of local IPs the edge process binds a
	// listener to for each network-port binding it learns from the node's
	// NetworkPorts RPC (server-networks phase 1b, ADR-0050). Default
	// ["127.0.0.1", "172.17.0.1"] — loopback plus the conventional docker0
	// bridge gateway, so sibling containers on the same node can reach a
	// network member's dedicated port but the public internet cannot (Global
	// Constraints of the phase-1b plan: never 0.0.0.0). A bind failure on one
	// IP (e.g. no docker0 interface on a dev box) is logged once and the
	// remaining IPs still get a listener (internal/proxy.RunNetworkPorts).
	NetworkPortBindIPs []string `yaml:"networkPortBindIps"`
	// ClusterListen is the mTLS gRPC address for cluster RPCs between control and
	// agent nodes. Required in agent mode; optional in control mode.
	ClusterListen string `yaml:"clusterListen"`
	// Cluster holds the mTLS certificate paths and peer addressing for cluster
	// communication. Required in agent mode; populated in control mode when remote
	// agent nodes are registered.
	Cluster clusterConfig `yaml:"cluster"`
	// Bootstrap configures the token-gated node bootstrap HTTP endpoint
	// (ADR-0041 / F2b). Empty Listen disables it.
	Bootstrap bootstrapConfig `yaml:"bootstrap"`
	// PublicApi gates the public API surface (ADR-0029). Empty grpcListen/httpListen
	// → the public listeners are NOT started (inert default). When active, Caddy
	// fronts these loopback listeners and enforces TLS + ttk_ key auth.
	PublicApi publicApiConfig `yaml:"publicApi"`
	DataPlane dataPlaneConfig `yaml:"dataPlane"`
	// Fleet configures the ADR-0041 burst-node autoscaler. Disabled by default
	// (Enabled=false); all sub-fields are ignored unless Enabled=true.
	Fleet fleetConfig `yaml:"fleet"`
	// Frontproxy configures the per-region front-proxy run-mode (ADR-0041 / F4).
	// Only used when Mode is "frontproxy"; ignored otherwise.
	Frontproxy frontProxyConfig `yaml:"frontProxy"`
	// AutoTopUp configures the background auto-topup worker (2026-07-03-auto-topup
	// design). Rail 1 ("email-link") never charges automatically — it only sends a
	// one-click top-up link; "off" is a global kill-switch.
	AutoTopUp autoTopUpConfig `yaml:"autoTopup"`
	Limbo     limboConfig     `yaml:"limbo"`
	// CapacityBuffer configures the semi-auto capacity-buffer monitor (strategy
	// W2/D2): alert the operator when a region's free paid capacity stays below
	// target. It never provisions anything — dormant unless enabled.
	CapacityBuffer capacityBufferConfig `yaml:"capacityBuffer"`
	// MemWatch configures the pre-OOM memory-headroom monitor. Control node
	// only (it reads the composite metrics for every node). Dormant unless
	// enabled.
	MemWatch memWatchConfig `yaml:"memWatch"`
	// Rebalance configures the node-rebalance loop (tasks 9-12): control-node
	// only, dormant by default (Enabled=false). See rebalanceConfig's doc.
	Rebalance rebalanceConfig `yaml:"rebalance"`
	// CustomDomains configures customer-owned domains (spec
	// 2026-09-08-custom-domains-design.md). See customDomainsConfig's doc.
	CustomDomains customDomainsConfig `yaml:"customDomains"`
}

// customDomainsConfig configures customer-owned domains (spec
// 2026-09-08-custom-domains-design.md). Dormant values are safe defaults, not
// switches: the feature itself is gated by plan (AddServerDomain's allowlist),
// not by anything here — defaults apply unconditionally, the same way
// Rebalance's do, so a config that never touches this block still validates
// and runs with sane numbers.
type customDomainsConfig struct {
	MaxPerServer         int      `yaml:"maxPerServer"`         // default 3
	FailuresBeforeDemote int      `yaml:"failuresBeforeDemote"` // default 3
	CheckInterval        duration `yaml:"checkInterval"`        // default 6h (task 6 review, finding 3)
}

// ContributionConfig configures the "credits for contributions" program (spec
// 2026-08-28-earn-credits-design.md). All amounts are micro-dollars.
//
// Caps are counted AT SUBMISSION TIME and include pending rows: an accepted
// submission is a promise to pay, so the ceiling guards the door, not the payout.
//
// -1 disables a field, mirroring lowBalanceMicros' documented "-1 = off". It is
// the only way to express "stop paying for videos" or "pause the program now"
// from config, because the loader below rewrites 0 to the default and 0 can
// therefore never mean off. A disabled rate makes that kind unknown to the API,
// so its submissions are refused; a disabled cap refuses every submission, which
// is the manual pause lever the automatic ceiling cannot provide.
type ContributionConfig struct {
	PostMicros              int64 `yaml:"postMicros"`
	VideoMicros             int64 `yaml:"videoMicros"`
	ModpackMicros           int64 `yaml:"modpackMicros"`
	AccountMonthlyCapMicros int64 `yaml:"accountMonthlyCapMicros"`
	ProgramMonthlyCapMicros int64 `yaml:"programMonthlyCapMicros"`
	MonthlySubmissions      int   `yaml:"monthlySubmissions"`
}

type assistantPricesAlias = assistant.Prices
type assistantBudgetAlias = assistant.BudgetPolicy

// AssistantConfig drives the in-panel AI assistant (ADR-0099). Off by default;
// runs for the listed beta accounts, or for every account with AllAccounts.
// Model and prices live here, not in code. ANTHROPIC_API_KEY comes from the
// environment like PADDLE_API_KEY.
type AssistantConfig struct {
	Enabled      bool     `yaml:"enabled"`
	BetaAccounts []string `yaml:"betaAccounts"`
	// AllAccounts opens the assistant to every account; BetaAccounts is then
	// ignored. Only together with PlatformMonthCapMicros: per-account budgets
	// alone don't bound the sum over an open sign-up.
	AllAccounts bool `yaml:"allAccounts"`
	// PlatformMonthCapMicros caps the model spend of all accounts together in
	// a UTC calendar month. 0 = no platform cap (beta only).
	PlatformMonthCapMicros int64                           `yaml:"platformMonthCapMicros"`
	Model                  string                          `yaml:"model"`
	Effort                 string                          `yaml:"effort"`
	MaxTokens              int64                           `yaml:"maxTokens"`
	Prices                 map[string]assistantPricesAlias `yaml:"prices"`
	Budget                 assistantBudgetAlias            `yaml:"budget"`
	MaxToolCalls           int                             `yaml:"maxToolCalls"`
	TurnTimeout            duration                        `yaml:"turnTimeout"`
	RetentionDays          int                             `yaml:"retentionDays"`
	// Writes turns on S2: the assistant changes the server itself inside the
	// write whitelist, journaled for undo. The emergency switch — off keeps
	// reading and keeps "Undo turn" working for changes already made.
	Writes bool `yaml:"writes"`
	// MaxWritesPerTurn caps changes per turn (spec §2; design cap, not a
	// measurement). 0 = 5.
	MaxWritesPerTurn int `yaml:"maxWritesPerTurn"`
}

// maxWrites is MaxWritesPerTurn with its default.
func (a AssistantConfig) maxWrites() int {
	if a.MaxWritesPerTurn == 0 {
		return 5
	}
	return a.MaxWritesPerTurn
}

// panelFetchCut is where the panel's server-side fetch gives up (maple
// 2026-09-20). A turn that outlives it dies mid-stream on the owner's screen.
const panelFetchCut = 300 * time.Second

// publishedRetentionDays is the assistant-conversation retention the privacy
// page and the assistant drawer state to users (final review F3).
const publishedRetentionDays = 30

func (a AssistantConfig) validate() error {
	if !a.Enabled {
		return nil
	}
	if a.PlatformMonthCapMicros < 0 {
		return fmt.Errorf("assistant: platformMonthCapMicros must not be negative")
	}
	if a.AllAccounts && a.PlatformMonthCapMicros == 0 {
		return fmt.Errorf("assistant: allAccounts requires platformMonthCapMicros")
	}
	if !a.AllAccounts && len(a.BetaAccounts) == 0 {
		return fmt.Errorf("assistant: betaAccounts must list at least one account while enabled (or set allAccounts)")
	}
	if a.Model == "" {
		return fmt.Errorf("assistant: model is required")
	}
	if _, ok := a.Prices[a.Model]; !ok {
		return fmt.Errorf("assistant: no price configured for model %q", a.Model)
	}
	if a.MaxTokens <= 0 || a.MaxToolCalls <= 0 || a.RetentionDays <= 0 {
		return fmt.Errorf("assistant: maxTokens, maxToolCalls and retentionDays must be positive")
	}
	// Final review F3: two user-facing texts state "30 days" — change them in
	// the same commit as this check before allowing another value.
	if a.RetentionDays != publishedRetentionDays {
		return fmt.Errorf("assistant: retentionDays must be %d: the privacy page (web/app/(marketing)/privacy/page.tsx) "+
			"and the assistant drawer (web/components/server/AssistantPanel.tsx) tell users conversations are deleted after %d days; "+
			"change those texts together with this value", publishedRetentionDays, publishedRetentionDays)
	}
	if a.TurnTimeout.Duration <= 0 || a.TurnTimeout.Duration >= panelFetchCut {
		return fmt.Errorf("assistant: turnTimeout must be positive and under %s", panelFetchCut)
	}
	if a.Budget.MinMicros > a.Budget.MaxMicros {
		return fmt.Errorf("assistant: budget.minMicros exceeds budget.maxMicros")
	}
	if m := a.maxWrites(); a.Writes && (m < 1 || m > a.MaxToolCalls) {
		return fmt.Errorf("assistant: maxWritesPerTurn must be between 1 and maxToolCalls")
	}
	return nil
}

// capacityBufferConfig drives the semi-auto capacity policy (strategy W2/D2):
// alert the operator when a region's free paid capacity stays under target —
// the monitor never provisions anything. Dormant unless enabled.
type capacityBufferConfig struct {
	Enabled         bool     `yaml:"enabled"`
	MinFreeCores    float64  `yaml:"minFreeCores"`
	MinFreeRamMB    int      `yaml:"minFreeRamMB"`
	SustainedFor    duration `yaml:"sustainedFor"`
	AlertCooldown   duration `yaml:"alertCooldown"`
	RefusalCooldown duration `yaml:"refusalCooldown"`
	// Contention is the per-NODE CPU-contention detector (spec 2026-09-09
	// §3.1.3), which rides the same monitor and the same alert channel: it
	// watches whether the servers already on a node are getting the cores
	// they were promised, not whether there is room to sell more.
	//
	// Like alertCooldown/refusalCooldown next to it, 0/absent means "use the
	// default" (busyFraction 0.8, throttlePct 5, sustainedFor 5m,
	// alertCooldown 1h) — there is therefore no way to switch a single
	// trigger off from YAML, only to raise it out of practical reach
	// (busyFraction 1 fires only if measured usage exceeds the whole usable
	// ceiling, i.e. containers bursting into the reservation headroom).
	Contention struct {
		BusyFraction  float64  `yaml:"busyFraction"`
		ThrottlePct   float64  `yaml:"throttlePct"`
		SustainedFor  duration `yaml:"sustainedFor"`
		AlertCooldown duration `yaml:"alertCooldown"`
	} `yaml:"contention"`
	OVH struct {
		Plans []struct {
			PlanCode string `yaml:"planCode"`
			Label    string `yaml:"label"`
		} `yaml:"plans"`
		RegionDatacenters map[string][]string `yaml:"regionDatacenters"`
	} `yaml:"ovh"`
}

// memWatchConfig drives the pre-OOM memory-headroom monitor: alert the operator
// while a container is still alive but close to its cgroup limit, and write a
// periodic measurement line for the heap-reserve recalibration (ADR-0040 amend).
//
// The effective threshold is max(MinHeadroomMB, MinHeadroomPercent% of the
// container's limit): a fixed MB floor alone alerts constantly on small
// tiers (a couple hundred MB of normal idle headroom looks like a permanent
// breach) while being reached moments before the kernel kill on large tiers,
// so both bounds exist together (see memwatch.Config.MinHeadroomMB).
// MinHeadroomPercent <= 0 (the zero value) disables the percent bound, so an
// old config with no minHeadroomPercent behaves exactly as before.
type memWatchConfig struct {
	Enabled            bool     `yaml:"enabled"`
	Interval           duration `yaml:"interval"`
	LogInterval        duration `yaml:"logInterval"`
	MinHeadroomMB      float64  `yaml:"minHeadroomMB"`
	MinHeadroomPercent float64  `yaml:"minHeadroomPercent"`
	Sustain            duration `yaml:"sustain"`
	Cooldown           duration `yaml:"cooldown"`
}

// rebalanceConfig configures the dormant node-rebalance loop (internal/
// rebalance, tasks 9-12): it estimates each node's expected peak demand from
// recent activity (Windows) and, if a node looks like it will exceed its
// buffered ceiling (Buffer), tries to move its cheapest eligible hot server
// (Limits) onto a qualifying same-region node (MinGain hysteresis) — up to
// MaxMovesPerTick/MaxMovesPerDay.
//
// Enabled=false is the intended day-1 rollout state — see
// internal/rebalance.Config's doc comment: the loop still scores and logs
// every decision, it just never calls Move. All numeric fields default
// regardless of Enabled (not gated behind it, unlike capacityBufferConfig/
// memWatchConfig's thresholds) so a later enabled:true flip never suddenly
// hits an unvalidated value that was only silently tolerated while dormant.
//
// Like several other always-defaulted fields in this file (freeGrantHours,
// lowBalanceMicros, ...), 0/absent means "use the default" — there is no way
// to configure an explicit zero buffer or minGain; that is a known
// limitation of this convention, not new to rebalance.
type rebalanceConfig struct {
	Enabled  bool     `yaml:"enabled"`
	Interval duration `yaml:"interval"`
	// ActiveWindow/OwnerWindow feed rebalance.Windows{Active, Owner} — see
	// rebalance.Hot's doc for what "hot" means.
	ActiveWindow duration `yaml:"activeWindow"`
	OwnerWindow  duration `yaml:"ownerWindow"`
	// Buffer/MinGain feed rebalance.AtRisk/PickTarget directly: buffer is the
	// fraction of a node's usable ceiling held back as slack (0.15 = 15%);
	// minGain is the minimum post-move headroom improvement required before
	// a move is considered worth its transfer cost (hysteresis).
	Buffer  float64 `yaml:"buffer"`
	MinGain float64 `yaml:"minGain"`
	// MaxMoveMB/ServerCooldown feed rebalance.Limits — see plan.go's doc.
	MaxMoveMB      int64    `yaml:"maxMoveMB"`
	ServerCooldown duration `yaml:"serverCooldown"`
	// MaxMovesPerTick/MaxMovesPerDay bound how many servers the loop may
	// move automatically per Tick / per UTC calendar day.
	MaxMovesPerTick int `yaml:"maxMovesPerTick"`
	MaxMovesPerDay  int `yaml:"maxMovesPerDay"`
	// NoTargetAlertCooldown throttles the "at-risk node, no qualifying
	// target" operator alert per region — same class of guard as
	// capacityBufferConfig's alertCooldown/refusalCooldown and
	// memWatchConfig's cooldown (review of task 12, Important 3): without
	// it, the single most likely steady state in a small region alerts on
	// every tick, forever.
	NoTargetAlertCooldown duration `yaml:"noTargetAlertCooldown"`
}

// fleetConfig controls the ADR-0041 fleet autoscaler (burst-node provisioner).
// All fields are ignored unless Enabled=true (the default). The manager is
// wired inside the cluster transport block so it reuses the same nodeReg and
// nodeLiveness instances — do NOT set Enabled=true without a functioning
// cluster transport (CACert/Cert/Key/ClusterListen).
type fleetConfig struct {
	Enabled                 bool                         `yaml:"enabled"`
	FleetTag                string                       `yaml:"fleetTag"`
	TokenTTL                duration                     `yaml:"tokenTtl"`
	ProvisionTimeout        duration                     `yaml:"provisionTimeout"`
	WireInterval            duration                     `yaml:"wireInterval"`
	ReapInterval            duration                     `yaml:"reapInterval"`
	MaxNodesPerRegion       int                          `yaml:"maxNodesPerRegion"`
	HeavyRamMb              int                          `yaml:"heavyRamMb"`
	ClusterPort             int                          `yaml:"clusterPort"`
	BootstrapURL            string                       `yaml:"bootstrapUrl"`
	ImageTag                string                       `yaml:"imageTag"`
	AgentConfigYAMLTemplate string                       `yaml:"agentConfigYamlTemplate"`
	ControlEndpoint         string                       `yaml:"controlEndpoint"`
	ServerName              string                       `yaml:"serverName"`
	DOToken                 string                       `yaml:"doToken"`
	VultrToken              string                       `yaml:"vultrToken"`
	Regions                 map[string]fleetRegionConfig `yaml:"regions"`
	BudgetCapUsdMonth       float64                      `yaml:"budgetCapUsdMonth"`
	// AutoProvision arms the reactive scale-up path (NotifyPressure -> Provision).
	// Off by default: with fleet.enabled=true the operator still provisions nodes
	// manually (AdminProvisionNode); idle burst nodes are drained regardless.
	AutoProvision bool     `yaml:"autoProvision"`
	IdleCooldown  duration `yaml:"idleCooldown"`
	MinLifetime   duration `yaml:"minLifetime"`
}

// fleetRegionConfig holds provider/spec details for a single fleet region.
type fleetRegionConfig struct {
	Provider               string `yaml:"provider"`
	ProviderRegion         string `yaml:"providerRegion"`
	Size                   string `yaml:"size"`
	Image                  string `yaml:"image"`
	CostPerHourMicros      int64  `yaml:"costPerHourMicros"`
	HeavyProvider          string `yaml:"heavyProvider"`
	HeavyProviderRegion    string `yaml:"heavyProviderRegion"`
	HeavySize              string `yaml:"heavySize"`
	HeavyImage             string `yaml:"heavyImage"`
	HeavyCostPerHourMicros int64  `yaml:"heavyCostPerHourMicros"`
}

// frontProxyConfig configures the per-region front-proxy (ADR-0041 / F4). The
// front-proxy reuses the cluster block (mTLS certs + peerEndpoint) to fetch the
// region route map from control.
type frontProxyConfig struct {
	Region           string   `yaml:"region"`
	NodeEdgePort     int      `yaml:"nodeEdgePort"`    // port the node-edges listen on (front dials node_ip:this)
	RefreshInterval  duration `yaml:"refreshInterval"` // how often to re-fetch the route map (default 5s)
	DialTimeout      duration `yaml:"dialTimeout"`
	HandshakeTimeout duration `yaml:"handshakeTimeout"`
}

// publicApiConfig gates + configures the public API surface (ADR-0029). Empty
// grpcListen/httpListen → the public listeners are NOT started (inert default).
type publicApiConfig struct {
	GRPCListen      string `yaml:"grpcListen"`
	HTTPListen      string `yaml:"httpListen"`
	RateLimitPerMin int    `yaml:"rateLimitPerMin"`
	// MaxConcurrentLogStreams caps concurrent SSE /logs/stream connections per key.
	// 0/absent defaults to 3 when the public API is enabled.
	MaxConcurrentLogStreams int `yaml:"maxConcurrentLogStreams"`
	// MaxStreamDuration is the maximum lifetime of a single SSE log stream.
	// 0/absent defaults to 30m when the public API is enabled.
	MaxStreamDuration duration `yaml:"maxStreamDuration"`
	// TrustedProxyHops is the number of trusted reverse-proxy hops in front of
	// the public API listener (used to extract the real client IP from
	// X-Forwarded-For for per-IP rate limiting). 0/absent defaults to 1 (Caddy).
	TrustedProxyHops int `yaml:"trustedProxyHops"`
}

// bootstrapConfig configures the token-gated node bootstrap HTTP endpoint
// (ADR-0041 / F2b). Empty Listen disables it.
type bootstrapConfig struct {
	Listen           string   `yaml:"listen"` // e.g. "127.0.0.1:9092" (front by Caddy TLS in prod)
	IntermediateCert string   `yaml:"intermediateCert"`
	IntermediateKey  string   `yaml:"intermediateKey"`
	RootCert         string   `yaml:"rootCert"`        // returned to nodes as their trust anchor
	ControlEndpoint  string   `yaml:"controlEndpoint"` // e.g. "na.truetick.gg:9091"
	ServerName       string   `yaml:"serverName"`      // SAN to pin for control, e.g. "na.truetick.gg"
	LeafTTL          duration `yaml:"leafTtl"`         // default 90d if zero
	TokenTTL         duration `yaml:"tokenTtl"`        // default 15m if zero (used by F3 when minting)
}

// clusterConfig holds the mTLS certificate paths and peer addressing used for
// control↔agent cluster RPCs (ADR-0027 Phase B).
type clusterConfig struct {
	// CACert is the path to the CA certificate used to verify the peer.
	CACert string `yaml:"caCert"`
	// Cert is the path to this node's TLS certificate.
	Cert string `yaml:"cert"`
	// Key is the path to this node's TLS private key.
	Key string `yaml:"key"`
	// PeerEndpoint is the host:port of the control node's cluster listener.
	// Set on agent nodes; empty on control nodes (agents connect to the control).
	PeerEndpoint string `yaml:"peerEndpoint"`
	// PeerServerName is the SAN to pin when verifying the peer certificate.
	// Defaults to the hostname in PeerEndpoint if empty.
	PeerServerName string `yaml:"peerServerName"`
	// ControlCN is the CommonName of the control node's leaf certificate (e.g.
	// "na-control"). Set on agent nodes: the NodeService then rejects any caller
	// whose verified cert CN is not the control node (ADR-0041, H-2). Empty →
	// the check is DISABLED (logged at startup) so an un-migrated agent keeps
	// working. Note this is the control leaf's CN (-name), NOT PeerServerName
	// (which pins a SAN/hostname and may differ from the CN).
	ControlCN string `yaml:"controlCN"`
}

type dataPlaneConfig struct {
	Image           string   `yaml:"image"`
	PortFrom        int      `yaml:"portFrom"`
	PortTo          int      `yaml:"portTo"`
	Cores           float64  `yaml:"cores"`
	RAMMB           int      `yaml:"ramMb"`
	HeadroomCores   float64  `yaml:"headroomCores"`
	CpusPerServer   float64  `yaml:"cpusPerServer"`
	DefaultVersion  string   `yaml:"defaultVersion"`
	RconPassword    string   `yaml:"rconPassword"`
	RconPortOffset  int      `yaml:"rconPortOffset"`
	DataRoot        string   `yaml:"dataRoot"`
	BackupRoot      string   `yaml:"backupRoot"`
	BackupInterval  duration `yaml:"backupInterval"`
	BackupRetention int      `yaml:"backupRetention"`
	// BackupOpTimeout bounds a detached snapshot/restore. The request that
	// started it is long gone (the panel gives long ops 120s, an 18 GB world
	// takes ~3 min), so this is the only thing that stops a wedged operation.
	// Zero/absent keeps api.Service's 30-minute default (SetBackupOpTimeout).
	BackupOpTimeout       duration `yaml:"backupOpTimeout"`
	MaxConcurrentInstalls int      `yaml:"maxConcurrentInstalls"`
	MaxServersPerAccount  int      `yaml:"maxServersPerAccount"`
	MinFreeDiskMB         int64    `yaml:"minFreeDiskMb"`
	// MaxServerDiskMB is the per-server /data size cap in MB (ADR-0020 Layer 3).
	// 0/absent defaults to 10240 (10GB); -1/<=0 disables the quota sweep.
	MaxServerDiskMB int64 `yaml:"maxServerDiskMb"`
	// FileReadCapMB is the maximum bytes the file API returns for a single read
	// request, in MB. 0/absent defaults to 8 MB.
	FileReadCapMB int64 `yaml:"fileReadCapMb"`
	// CPUTiers maps RAM ceilings (MB) to guaranteed CPU quotas. Empty = use
	// cpusPerServer for all servers. Validated on load (ramMb>0, cpus>0).
	CPUTiers []cpuTierConfig `yaml:"cpuTiers"`
	// DiskTiers maps RAM ceilings (MB) to per-server disk caps (MB). Empty/absent
	// = built-in default table. Validated on load (ramMb>0, diskMb>0).
	// per-server-disk-quota.
	DiskTiers []diskTierConfig `yaml:"diskTiers"`
	// ProxyProtocol gates PROXY v2 codec for a DDoS edge (ADR-0023). Inert by default.
	ProxyProtocol proxyProtocolConfig `yaml:"proxyProtocol"`
	// Sftp configures the built-in SFTP server (disabled by default).
	Sftp sftpConfig `yaml:"sftp"`
	// Extra-port derivation (extra-ports feature): a server's i-th extra host port
	// is gamePort + ExtraPortBaseOffset + i*ExtraPortStride — derived like RCON, never
	// allocated. Bands must not overlap the game range [PortFrom,PortTo] or the rcon
	// band (PortFrom+RconPortOffset .. PortTo+RconPortOffset).
	ExtraPortBaseOffset    int `yaml:"extraPortBaseOffset"`
	ExtraPortStride        int `yaml:"extraPortStride"`
	MaxExtraPortsPerServer int `yaml:"maxExtraPortsPerServer"`
	// BedrockAdvertiseIP is the public IPv4 Geyser's NetherNet signaling tells
	// Bedrock players to reach this node on. Empty = publicIp, the right answer
	// on every agent node; set it where publicIp is deliberately empty (na-1,
	// the control box, whose empty public_ip DNS code relies on).
	BedrockAdvertiseIP string `yaml:"bedrockAdvertiseIp"`
	// Database configures the optional per-server MariaDB provisioner (Ф4).
	// Inert when Enabled=false (default); DatabaseOps remains nil and all
	// database RPCs return Unimplemented.
	Database dbConfig `yaml:"database"`
	// FreePoolCores is this node's separate free-pool core budget (free tier,
	// spec §5a). 0/absent = free tier disabled on this node. Free and paid
	// admission are accounted separately (a free server's usage never counts
	// against the paid sum, or vice versa), but the budget itself is
	// SUBTRACTIVE: it is carved OUT of the paid ceiling (paid admission uses
	// Cores-HeadroomCores-FreePoolCores), so the combined physical worst case
	// can never exceed Cores-HeadroomCores — validated below to stay >= 0.
	FreePoolCores float64 `yaml:"freePoolCores"`
	// ImageProfiles overrides defaultImageProfiles per server type (keyed by
	// the server's Type, e.g. "VELOCITY"). Server types with no entry here and
	// no built-in default use the legacy itzg/minecraft-server path unchanged.
	ImageProfiles map[string]imageProfileConfig `yaml:"imageProfiles"`
	// ExperimentalTypes gates hidden server types (PUMPKIN) to specific
	// accounts: type -> account ids. Absent/empty entry = the type is closed
	// to everyone — a forgotten config entry never silently opens a hidden
	// type to the public API (task-4, pumpkin-community-server).
	ExperimentalTypes map[string][]string `yaml:"experimentalTypes"`
	// NetworkPortRange is the node-local Velocity edge port band
	// AttachServerToNetwork allocates from (ADR-0050 phase 1b port-routing,
	// migration 0054). Both zero (unset) defaults to 32300-32767 — clear of
	// every committed fleet config's extra-ports envelope (25600-25699 game
	// range -> envelope top 32199 on config.prod/config.edge.prod/
	// config.example/config.local; 25700-25799 game range -> envelope top
	// 32299 on config.agent.prod/config.eu-edge.prod — the wider of the two
	// is what sets this floor) and below the Linux ephemeral port range
	// floor (32768). Validated on load to sit clear of the game port range,
	// the rcon band, the extra-ports envelope, AND the ephemeral range
	// itself (fix-wave-1, finding F1: the original 33000-33999 default sat
	// entirely inside 32768+, so listeners bound there — task 5 — could
	// collide with this node's own outbound sockets; a first attempt at
	// 32200-32767 was still wrong — it collided with the wider
	// 25700-25799-based envelope actually used by config.agent.prod/
	// config.eu-edge.prod.example.yaml, caught by TestAgentProdExampleLoads/
	// TestEUEdgeProdExampleLoads).
	NetworkPortRange networkPortRangeConfig `yaml:"networkPortRange"`
	// ExternalPortRange is the node-local public port band external-backend
	// servers (external_backend_port on ServerSpec) allocate their public
	// listener from (task 4 of the external-backend-port feature). Both zero
	// (unset) defaults to 33000-33511. Deliberately ABOVE the Linux ephemeral
	// port range floor (32768) — see validateExternalPortRange for why this
	// diverges from NetworkPortRange, which is deliberately BELOW it.
	ExternalPortRange externalPortRangeConfig `yaml:"externalPortRange"`
	// BurstFactor arms model-B CPU mechanics (strategy W3, ADR-0053-to-be):
	// each mc container gets CPUShares proportional to its tier baseline (the
	// contention guarantee) and a hard cap of baseline*BurstFactor instead of
	// baseline (the best-effort burst ceiling). 0 = burst off: cap = baseline,
	// docker-default weight. Not quite pre-W3 to the byte — the CPU reconcile
	// may write an explicit 1024 into HostConfig.CpuShares where pre-W3 left it
	// unset, which is the same cgroup weight, just no longer the same inspect
	// output. Values in (0,1) are rejected: burst below baseline would weaken
	// the tier guarantee.
	BurstFactor float64 `yaml:"burstFactor"`
	// HeapMetrics controls the optional read-only JMX heap exporter mounted
	// into game containers, replacing the panel's constant container-RSS
	// number with the JVM's own live heap gauges. Disabled by default.
	HeapMetrics heapMetricsConfig `yaml:"heapMetrics"`

	// rconKey is the node RCON key (api-01). Not YAML: loadRconKey reads or
	// creates <dataRoot>/.rcon/key at startup. Every container's own RCON
	// password is derived from it (internal/rcon); RconPassword above is only
	// the legacy node-wide password that containers created before per-server
	// passwords keep until their next start, and that the dialer falls back to.
	rconKey []byte
}

// heapMetricsConfig controls the optional read-only JMX heap exporter
// (assets/heap-exporter.yaml) mounted into game containers. Disabled by
// default (Enabled=false). AgentJar and ConfigFile must live in the SAME host
// directory — internal/provision.Provisioner mounts that one directory
// read-only into the container (a single ROMount covers both files), so a
// split directory would silently drop one of them from the mount.
//
// THE PATHS ARE READ FROM TWO SIDES — they must resolve identically in both.
// This process runs in a container on every real node, and the SAME string is
// used for:
//
//	os.Stat(AgentJar)  — the provisioner's preflight, resolved INSIDE this
//	                     container;
//	the game container's bind-mount SOURCE — resolved on the HOST by dockerd.
//
// So the node's agent directory must be bind-mounted into THIS container at
// the SAME path it has on the host (compose.prod.yml controlplane /
// compose.agent.yml agent carry `/srv/mchost/agents:/srv/mchost/agents:ro`;
// pinned by heapmount_compose_test.go). Without the mount the preflight
// ENOENTs and the feature is silently inert. Mounted at a DIFFERENT container
// path it is worse: the preflight passes, -javaagent is added, and dockerd
// creates an empty host dir — the jar is absent and a missing javaagent aborts
// JVM startup for every game container that restarts.
type heapMetricsConfig struct {
	Enabled    bool   `yaml:"enabled"`
	AgentJar   string `yaml:"agentJar"`
	ConfigFile string `yaml:"configFile"`
	// PortOffset derives the host port the exporter is published on
	// (127.0.0.1 only): game base port + PortOffset. Required (> 0) when
	// enabled, and the resulting band [portFrom+off, portTo+off] must be clear
	// of every other band this node carves out — see validateHeapPortBand.
	PortOffset int `yaml:"portOffset"`
}

// networkPortRangeConfig is the YAML representation of dataPlane.networkPortRange
// (ADR-0050 phase 1b): an inclusive [From,To] band of node-local ports
// server-networks attach allocates the proxy-facing edge port from.
type networkPortRangeConfig struct {
	From int `yaml:"from"`
	To   int `yaml:"to"`
}

// externalPortRangeConfig is the YAML representation of
// dataPlane.externalPortRange: an inclusive [From,To] band of node-local
// public ports external-backend servers allocate their public listener from.
type externalPortRangeConfig struct {
	From int `yaml:"from"`
	To   int `yaml:"to"`
}

// dbConfig controls the optional MariaDB provisioner that creates/drops
// per-server databases on this node (Ф4). Enabled=false (the default) is
// fully inert — no sql.Open, no pool, no driver import side-effects beyond
// what dbprov already registers.
type dbConfig struct {
	Enabled bool `yaml:"enabled"`
	// AdminDSN is the admin connection string, e.g.
	// "root:rootpw@tcp(127.0.0.1:3306)/".  Required when Enabled=true.
	AdminDSN string `yaml:"adminDsn"`
	// PluginHost is the hostname or IP that Minecraft plugins use to reach
	// MariaDB, e.g. "172.17.0.1" (the docker-bridge gateway). Required when
	// Enabled=true; the value is returned verbatim by CreateDatabase.
	PluginHost string `yaml:"pluginHost"`
	// PluginPort is the port plugins use. Default 3306.
	PluginPort int `yaml:"pluginPort"`
}

// autoTopUpConfig controls the background auto-topup worker (spec
// 2026-07-03-auto-topup-design.md). Rail 1 ("email-link") never charges
// automatically — it only sends a one-click top-up link; "off" is a global
// kill-switch.
type autoTopUpConfig struct {
	Mode            string `yaml:"mode"`            // "email-link" (default) | "off"
	IntervalSeconds int    `yaml:"intervalSeconds"` // worker tick period, default 60
}

// cpuTierConfig is the YAML representation of a single CPU tier entry.
// Two forms: `{ramMb, cpus}` (baseline only; burst = cpus × burstFactor) and
// `{ramMb, baseline, burst}` (model B two-column, spec 2026-09-09 §3.1).
// `cpus` and `baseline` are aliases — exactly one must be set.
type cpuTierConfig struct {
	RamMB    int     `yaml:"ramMb"`
	CPUs     float64 `yaml:"cpus"`
	Baseline float64 `yaml:"baseline"`
	Burst    float64 `yaml:"burst"`
}

// baseline resolves the alias pair; validation guarantees exactly one is set.
func (t cpuTierConfig) baseline() float64 {
	if t.Baseline > 0 {
		return t.Baseline
	}
	return t.CPUs
}

// diskTierConfig is the YAML representation of a single disk tier entry.
type diskTierConfig struct {
	RamMB  int   `yaml:"ramMb"`
	DiskMB int64 `yaml:"diskMb"`
}

// imageProfileConfig is the YAML representation of a single image profile
// override (dataPlane.imageProfiles, keyed by server type). See ImageProfile
// for field semantics. An override fully replaces the built-in default (no
// field-level merge), so validated on load requires image non-empty,
// gamePort>0, dataMount non-empty and pinEnv non-empty — a partial override
// (e.g. only image/gamePort) would otherwise silently drop the version pin
// (ADR-0050: unpinned images resolve to a SNAPSHOT build) and the data
// mount (falls back to the wrong default, losing data on recreate).
type imageProfileConfig struct {
	Image           string            `yaml:"image"`
	GamePort        int               `yaml:"gamePort"`
	DataMount       string            `yaml:"dataMount"`
	NoRcon          bool              `yaml:"noRcon"`
	DefaultMemoryMB int               `yaml:"defaultMemoryMb"`
	PinEnv          map[string]string `yaml:"pinEnv"`
}

// ImageProfile describes how to run a non-standard-Minecraft container image
// for a server type (proxy types like VELOCITY): a different image, game
// port, data mount, no RCON, and env vars that pin the image to a specific
// version (ADR-0050 — these images default to a SNAPSHOT build when
// unpinned). Consumed by internal/provision to build the container spec.
type ImageProfile struct {
	Image           string
	GamePort        int
	DataMount       string
	NoRcon          bool
	DefaultMemoryMB int
	PinEnv          map[string]string
}

// defaultImageProfiles is the built-in image-profile table, used when
// dataPlane.imageProfiles has no entry for a server type. VELOCITY's version
// is pinned via VELOCITY_VERSION: the itzg/mc-proxy image resolves an
// unpinned "latest" to the newest build overall, which for Velocity's 4.0.0
// version group is currently a 4.1.0-SNAPSHOT dev build, not a tagged
// release (verified against fill.papermc.io/v3/projects/velocity and the
// papermc.io/downloads/velocity page on 2026-07-20: 4.0.0 build 6,
// 2026-07-14, channel STABLE, is the latest non-SNAPSHOT release).
var defaultImageProfiles = map[string]ImageProfile{
	"VELOCITY": {
		Image:           "itzg/mc-proxy",
		GamePort:        25577,
		DataMount:       "/server",
		NoRcon:          true,
		DefaultMemoryMB: 512,
		PinEnv:          map[string]string{"VELOCITY_VERSION": "4.0.0"},
	},
	// PUMPKIN is the Rust-based server core (github.com/Pumpkin-MC/Pumpkin), a
	// hidden experimental type: a single server gifted to their community.
	// Still pinned by a sha tag even though the project now HAS a release: the
	// first one, 0.1.0-dev+26.2-26.45 (commit 8d0d0d3, published 2026-09-04,
	// prerelease=false — read off api.github.com/repos/Pumpkin-MC/Pumpkin/
	// releases). That version string carries a "+" and never became a registry
	// tag; the three tags that exist for it — 0.1.0-dev, latest, master — all
	// float. On 2026-09-05 those three and sha-8d0d0d3 resolved to one manifest
	// digest (sha256:8978744e99cf...), so only the sha- tag is immutable.
	// Bumping it stays a deliberate step.
	// sha-8d0d0d3 replaced sha-faf8c50 (which we ran 2026-07-25 .. 2026-09-05)
	// for two reasons, both measured on dev-dedic in our own container shape:
	//   - SIGTERM is finally handled (upstream PR #3194, merged 2026-09-03, an
	//     ancestor of this release): `docker stop -t 30` takes 0.27 s and exits
	//     0 after a real "Completed save! The server has stopped.", where
	//     sha-faf8c50 burned all 30 s and exited 137 (SIGKILL). That was the
	//     single gate keeping PUMPKIN on always-on instead of wake-on-join.
	//   - idle CPU at 0 players fell from ~100% of the allotted core to ~0.5%
	//     (upstream PR #2524: the stdin console task busy-looped on EOF, which
	//     is exactly what a TTY-less container hands it).
	// ⚠️ THE BUMP IS A ONE-WAY DOOR. This build rewrites world/level.dat
	// (364 -> 488 bytes: it gains a `dimensions` field), and sha-faf8c50 then
	// panics on that same world at pumpkin/src/server/mod.rs:180 —
	// "Deserialization error: Serde error: missing field `dimensions`" — and
	// exits 1. Measured 2026-09-05 on a copy of the live na-1 world. Rolling
	// the image back therefore also needs the world restored from a copy taken
	// BEFORE the bump; the tag alone is not a rollback.
	// DataMount=/pumpkin is the image's WORKDIR; GamePort 25565 is its EXPOSE,
	// both re-verified against this sha tag's image config blob. Its User is
	// now the NAME "pumpkin" instead of a numeric id, but that user is still
	// uid/gid 2613 (`id` inside the container), so provision's chown is
	// unchanged. The build also opens Bedrock listeners on 19132/19133 inside
	// the container; we publish neither.
	// PinEnv is left unset: the version is entirely determined by the image
	// tag, Pumpkin has no version-pinning env var (config is the pumpkin.toml
	// file, see provision).
	"PUMPKIN": {
		Image:           "ghcr.io/pumpkin-mc/pumpkin:sha-8d0d0d3",
		GamePort:        25565,
		DataMount:       "/pumpkin",
		NoRcon:          false,
		DefaultMemoryMB: 4096,
	},
}

// sftpConfig controls the built-in SFTP server that exposes each server's /data
// volume over SSH file transfer. Disabled by default (Enabled=false).
type sftpConfig struct {
	Enabled     bool   `yaml:"enabled"`
	Listen      string `yaml:"listen"`
	HostKeyPath string `yaml:"hostKeyPath"`
}

// limboConfig gates the in-proxy wake-limbo (spec 2026-07-14-wake-limbo-design).
// Read by the edge process; enabled=false keeps the legacy hold path only.
type limboConfig struct {
	Enabled          bool     `yaml:"enabled"`
	MaxWait          duration `yaml:"maxWait"`          // cap on time-in-limbo; then honest kick
	MaxSessionsPerIP int      `yaml:"maxSessionsPerIP"` // parallel limbo sessions per client IP
	// AllowModdedClients lets Forge/NeoForge clients (whose handshake carries a
	// "\0FML…" tail) into the limbo too. Off by default because the limbo speaks
	// plain vanilla and no modded client had been tested against it; modern Forge
	// does join vanilla servers, so this is here to be settled by a live client
	// rather than by an assumption. Off = such joins take the login-screen hold.
	AllowModdedClients bool `yaml:"allowModdedClients"`
}

// proxyProtocolConfig controls PROXY v2 header handling between a DDoS edge and
// backends (ADR-0023). Zero value (both flags false, no CIDRs) is inert.
type proxyProtocolConfig struct {
	FromEdge         bool     `yaml:"fromEdge"`
	ToBackend        bool     `yaml:"toBackend"`
	TrustedEdgeCIDRs []string `yaml:"trustedEdgeCIDRs"`
}

// validateProxyProtocol: toBackend is independent of fromEdge. With no DDoS
// edge in front, the edge proxy observes the real client IP directly
// (conn.RemoteAddr) and forwards it. trustedEdgeCIDRs only matter when
// stripping an inbound header, i.e. when fromEdge is on.
func (c config) validateProxyProtocol() error {
	pp := c.DataPlane.ProxyProtocol
	if !pp.FromEdge && len(pp.TrustedEdgeCIDRs) > 0 {
		return fmt.Errorf("dataPlane.proxyProtocol.trustedEdgeCIDRs has no effect unless fromEdge is true")
	}
	// Fail closed (M-7): trusting an inbound PROXY header without restricting the
	// source lets any peer reaching the port forge the real client IP (defeating
	// IP bans / geo / anti-cheat / audit). Require an explicit trusted-edge
	// allowlist whenever fromEdge is on — don't lean on the external firewall alone.
	if pp.FromEdge && len(pp.TrustedEdgeCIDRs) == 0 {
		return fmt.Errorf("dataPlane.proxyProtocol.fromEdge requires a non-empty trustedEdgeCIDRs (else any peer can spoof the client IP)")
	}
	_, err := c.trustedEdge()
	return err
}

// trustedEdge parses the configured trusted-edge CIDRs into IPNets.
func (c config) trustedEdge() ([]*net.IPNet, error) {
	var out []*net.IPNet
	for _, s := range c.DataPlane.ProxyProtocol.TrustedEdgeCIDRs {
		_, n, err := net.ParseCIDR(s)
		if err != nil {
			return nil, fmt.Errorf("invalid trustedEdgeCIDRs entry %q: %w", s, err)
		}
		out = append(out, n)
	}
	return out, nil
}

// statsIntervalHeadlineWarning reports the poll cadences that make the panel's
// "not keeping up" badge lie about a HEALTHY server, or "" when the configured
// cadence is safe.
//
// The link is not obvious from either end, which is why it is checked here
// rather than only described: serverstats.HeadlineTPS exempts a covered
// window's first step from its "the previous step advanced too" rule, and for
// one poll after every player join that step is the one ticking resumed in.
// serverstats.HeadlineFloorTPS bounds how far that understates the rate —
// one poll interval of dead time out of (window - interval) seconds — and the
// bound falls as the cadence widens: 18.18 TPS at the shipped 5s, 16 at 10s,
// against an 18 TPS alarm threshold. Past that point roughly every second
// join paints a healthy server red for ~10 seconds.
//
// This is a warning, deliberately not a validation error. A cadence this wide
// is a metrics-quality problem; refusing to start the control plane over it
// would take wake-on-join, metering and the whole panel down with it, which is
// the larger harm by far. cmd/controlplane's
// TestShippedConfigsKeepTheHeadlineFloorAboveTheAlarmThreshold is the hard
// gate for the templates we actually ship; this catches a box-local edit.
func statsIntervalHeadlineWarning(interval time.Duration) string {
	floor := serverstats.HeadlineFloorTPS(serverstats.HeadlineWindow, interval, 0)
	if floor >= serverstats.TPSAlarmThreshold {
		return ""
	}
	return fmt.Sprintf("statsInterval %s: one poll after a player joins, a healthy server's %s headline "+
		"can read as low as %.1f TPS — under the %.0f TPS \"not keeping up\" threshold on the panel badge "+
		"and the Discord alert. Every shipped config uses 5s; widen this and healthy servers show red.",
		interval, serverstats.HeadlineWindow, floor, serverstats.TPSAlarmThreshold)
}

// validateLoaded applies defaults and validates a config struct that has
// already been decoded from YAML. It is pure (no I/O) so it can be unit-tested
// without a real config file. loadConfig calls this after unmarshalling.
func validateLoaded(c config) (config, error) {
	if c.Listen == "" || c.GRPCListen == "" || c.RESTListen == "" {
		return config{}, fmt.Errorf("listen, grpcListen and restListen are required")
	}
	if c.StartTimeout.Duration <= 0 || c.PollInterval.Duration <= 0 || c.IdleTimeout.Duration <= 0 {
		return config{}, fmt.Errorf("startTimeout, pollInterval and idleTimeout must be > 0")
	}
	if c.MeterInterval.Duration <= 0 || c.RatePerGBHourUSD <= 0 {
		return config{}, fmt.Errorf("meterInterval and ratePerGbHourUsd must be > 0")
	}
	// Whole seconds only. billing.Meter.cost converts the interval with integer
	// division by time.Second, so anything under a second truncates to zero and
	// EVERY charge becomes zero — while the sweep takes its "nothing to charge"
	// branch, logs nothing and keeps pinging its dead-man-switch. All metered
	// revenue would disappear with every signal reporting health (audit
	// 2026-08-27). A non-multiple silently drops its remainder the same way.
	if c.MeterInterval.Duration%time.Second != 0 {
		return config{}, fmt.Errorf("meterInterval must be a whole number of seconds (got %v): "+
			"sub-second and fractional values truncate to a smaller or zero charge", c.MeterInterval.Duration)
	}
	if c.FlatRatePerGBMonthUSD < 0 {
		return config{}, fmt.Errorf("flatRatePerGbMonthUsd must be >= 0 (omit or 0 for the $3 default)")
	}
	if c.FlatRatePerGBMonthUSD == 0 {
		c.FlatRatePerGBMonthUSD = 3.0 // ADR-0012 flat rate
	}
	if c.MaxDiscountBps > 10000 {
		return config{}, fmt.Errorf("maxDiscountBps must be <= 10000 (basis points; 5000 = 50%%)")
	}
	if c.MaxDiscountBps == 0 {
		c.MaxDiscountBps = 5000 // ADR-0076 policy: partners pay half
	}
	if c.MaxDiscountBps < 0 {
		c.MaxDiscountBps = 0 // -1 = discounts disabled
	}
	if c.SignupCreditMicros == 0 {
		c.SignupCreditMicros = 1_000_000 // $1 trial credit (was $0.25; activation); -1 = none
	}
	if c.ReferralRefereeBonusMicros == 0 {
		c.ReferralRefereeBonusMicros = 1_000_000 // $1
	}
	if c.ReferralRefererRewardMicros == 0 {
		c.ReferralRefererRewardMicros = 3_000_000 // $3
	}
	if c.ReferralMinTopUpMicros == 0 {
		c.ReferralMinTopUpMicros = 5_000_000 // $5 (matches min top-up)
	}
	if c.ReferralMaxPerReferrer == 0 {
		c.ReferralMaxPerReferrer = 20 // $60 ceiling per referrer
	}
	if c.FreeGrantHours == 0 {
		c.FreeGrantHours = 20 // monthly free-tier awake-hour grant (spec §5a)
	}
	if c.FreeGrantHours < 0 {
		return config{}, fmt.Errorf("freeGrantHours must be >= 0")
	}
	if c.Contribution.PostMicros == 0 {
		c.Contribution.PostMicros = 3_000_000 // $3
	}
	if c.Contribution.VideoMicros == 0 {
		c.Contribution.VideoMicros = 5_000_000 // $5
	}
	if c.Contribution.ModpackMicros == 0 {
		c.Contribution.ModpackMicros = 10_000_000 // $10
	}
	if c.Contribution.AccountMonthlyCapMicros == 0 {
		c.Contribution.AccountMonthlyCapMicros = 50_000_000 // $50/mo per account
	}
	if c.Contribution.ProgramMonthlyCapMicros == 0 {
		c.Contribution.ProgramMonthlyCapMicros = 300_000_000 // $300/mo program-wide
	}
	if c.Contribution.MonthlySubmissions == 0 {
		c.Contribution.MonthlySubmissions = 6 // -1 = no monthly limit
	}
	if c.Contribution.PostMicros < -1 || c.Contribution.VideoMicros < -1 || c.Contribution.ModpackMicros < -1 {
		return config{}, fmt.Errorf("contribution rate micros must be >= -1 (-1 disables the kind)")
	}
	if c.Contribution.AccountMonthlyCapMicros < -1 || c.Contribution.ProgramMonthlyCapMicros < -1 {
		return config{}, fmt.Errorf("contribution cap micros must be >= -1 (-1 pauses the program)")
	}
	if c.Contribution.MonthlySubmissions < -1 {
		return config{}, fmt.Errorf("contribution.monthlySubmissions must be >= -1 (-1 = no limit)")
	}
	// Only compare real ceilings: a -1 program cap already refuses everything,
	// so an account cap "above" it is not a misconfiguration.
	if c.Contribution.AccountMonthlyCapMicros >= 0 && c.Contribution.ProgramMonthlyCapMicros >= 0 &&
		c.Contribution.AccountMonthlyCapMicros > c.Contribution.ProgramMonthlyCapMicros {
		return config{}, fmt.Errorf("contribution.accountMonthlyCapMicros must be <= programMonthlyCapMicros")
	}
	if c.LowBalanceMicros == 0 {
		c.LowBalanceMicros = 500_000 // on (any value but -1); the warning goes by runway, not this amount
	}
	if c.AutoTopUp.Mode == "" {
		c.AutoTopUp.Mode = "email-link"
	}
	switch c.AutoTopUp.Mode {
	case "email-link", "off":
	default:
		return config{}, fmt.Errorf("autoTopup.mode: invalid mode %q (want email-link|off)", c.AutoTopUp.Mode)
	}
	if c.AutoTopUp.IntervalSeconds == 0 {
		c.AutoTopUp.IntervalSeconds = 60
	}
	if c.AutoTopUp.IntervalSeconds < 10 {
		return config{}, fmt.Errorf("autoTopup.intervalSeconds: %d too aggressive (min 10)", c.AutoTopUp.IntervalSeconds)
	}
	if c.StatsInterval.Duration <= 0 {
		return config{}, fmt.Errorf("statsInterval must be > 0")
	}
	if c.ReconcileInterval.Duration <= 0 {
		return config{}, fmt.Errorf("reconcileInterval must be > 0")
	}
	dp := c.DataPlane
	if dp.Image == "" || dp.PortFrom <= 0 || dp.PortTo < dp.PortFrom ||
		dp.Cores <= dp.HeadroomCores || dp.RAMMB <= 0 || dp.CpusPerServer <= 0 || dp.DataRoot == "" || dp.BackupRoot == "" {
		return config{}, fmt.Errorf("invalid dataPlane config (image, portRange, cores>headroom, ramMb>0, cpusPerServer>0, dataRoot, backupRoot)")
	}
	if dp.RconPortOffset <= (dp.PortTo - dp.PortFrom) {
		return config{}, fmt.Errorf("rconPortOffset must exceed the game port range width")
	}
	if dp.FreePoolCores < 0 || dp.FreePoolCores > dp.Cores-dp.HeadroomCores {
		return config{}, fmt.Errorf("dataPlane.freePoolCores must be >= 0 and <= cores-headroomCores")
	}
	if c.DataPlane.ExtraPortBaseOffset == 0 {
		c.DataPlane.ExtraPortBaseOffset = 2000
	}
	if c.DataPlane.ExtraPortStride == 0 {
		c.DataPlane.ExtraPortStride = 500
	}
	if c.DataPlane.MaxExtraPortsPerServer == 0 {
		c.DataPlane.MaxExtraPortsPerServer = 10
	}
	{
		dp := c.DataPlane
		width := dp.PortTo - dp.PortFrom
		// slot-0 band must start strictly above the rcon band's top.
		if dp.ExtraPortBaseOffset <= dp.RconPortOffset+width {
			return config{}, fmt.Errorf("extraPortBaseOffset must exceed rconPortOffset + game-range width (rcon band would collide)")
		}
		// slot bands must not overlap each other.
		if dp.ExtraPortStride <= width {
			return config{}, fmt.Errorf("extraPortStride must exceed the game port range width")
		}
		// keep the highest band below the Linux ephemeral range (32768) to avoid
		// colliding with outbound sockets.
		top := dp.PortTo + dp.ExtraPortBaseOffset + (dp.MaxExtraPortsPerServer-1)*dp.ExtraPortStride
		if dp.MaxExtraPortsPerServer > 0 && top >= 32768 {
			return config{}, fmt.Errorf("extra port bands reach %d which is in the ephemeral range (>=32768); lower offsets or max", top)
		}
		c.DataPlane = dp
	}
	if c.DataPlane.NetworkPortRange.From == 0 && c.DataPlane.NetworkPortRange.To == 0 {
		c.DataPlane.NetworkPortRange = networkPortRangeConfig{From: 32300, To: 32767}
	}
	if err := c.validateNetworkPortRange(); err != nil {
		return config{}, err
	}
	if c.DataPlane.ExternalPortRange.From == 0 && c.DataPlane.ExternalPortRange.To == 0 {
		c.DataPlane.ExternalPortRange = externalPortRangeConfig{From: 33000, To: 33511}
	}
	if err := c.validateExternalPortRange(); err != nil {
		return config{}, err
	}
	for _, t := range dp.CPUTiers {
		if t.RamMB <= 0 {
			return config{}, fmt.Errorf("invalid cpuTiers entry: ramMb must be > 0 (got ramMb=%d)", t.RamMB)
		}
		if (t.CPUs > 0) == (t.Baseline > 0) {
			return config{}, fmt.Errorf("invalid cpuTiers entry ramMb=%d: set exactly one of cpus or baseline (> 0)", t.RamMB)
		}
		if t.Burst != 0 && t.Burst < t.baseline() {
			return config{}, fmt.Errorf("invalid cpuTiers entry ramMb=%d: burst must be >= baseline (burst=%g baseline=%g)", t.RamMB, t.Burst, t.baseline())
		}
	}
	for _, t := range dp.DiskTiers {
		if t.RamMB <= 0 || t.DiskMB <= 0 {
			return config{}, fmt.Errorf("invalid diskTiers entry: ramMb and diskMb must be > 0 (got ramMb=%d diskMb=%d)", t.RamMB, t.DiskMB)
		}
	}
	for st, p := range dp.ImageProfiles {
		if p.Image == "" || p.GamePort <= 0 || len(p.PinEnv) == 0 || p.DataMount == "" || p.DefaultMemoryMB <= 0 {
			return config{}, fmt.Errorf("invalid imageProfiles[%s]: image, gamePort>0, dataMount, pinEnv and defaultMemoryMb>0 are all required (a profile must pin its payload version — ADR-0050 — and its heap floor)", st)
		}
	}
	if dp.BackupInterval.Duration <= 0 || dp.BackupRetention < 1 {
		return config{}, fmt.Errorf("backupInterval must be > 0 and backupRetention must be >= 1")
	}
	if c.StartTimeoutModded.Duration <= 0 {
		c.StartTimeoutModded.Duration = 10 * time.Minute
	}
	if c.DataPlane.MaxConcurrentInstalls <= 0 {
		c.DataPlane.MaxConcurrentInstalls = 2
	}
	if c.DataPlane.MaxServersPerAccount == 0 {
		c.DataPlane.MaxServersPerAccount = 5 // per-account cap (ADR-0020); -1 = unlimited
	}
	if c.DataPlane.MinFreeDiskMB == 0 {
		c.DataPlane.MinFreeDiskMB = 2048 // min free disk in MB (ADR-0020); -1 = off
	}
	if c.DataPlane.MaxServerDiskMB == 0 {
		c.DataPlane.MaxServerDiskMB = 10240 // per-server disk cap in MB (ADR-0020); -1 = off
	}
	if c.DataPlane.FileReadCapMB == 0 {
		c.DataPlane.FileReadCapMB = 8 // single-read cap for the file API in MB
	}
	if c.DataPlane.Sftp.Listen == "" {
		c.DataPlane.Sftp.Listen = ":2222"
	}
	if c.DataPlane.Sftp.HostKeyPath == "" {
		c.DataPlane.Sftp.HostKeyPath = filepath.Join(c.DataPlane.DataRoot, ".sftp", "host_ed25519")
	}
	if c.QuotaSweepInterval.Duration == 0 {
		c.QuotaSweepInterval.Duration = 10 * time.Minute // disk-quota sweep cadence (ADR-0020)
	}
	// modSkipEnabled: true was refused outright by review round 2, Crit-1
	// while store.InstallableMods had zero non-test callers. Task 7 (spec
	// 2026-08-23-plugin-install-validity) wires that filter into
	// cluster.SpecFromStore and provision.Provisioner.Spec in the same commit
	// as removing this reject, so true is now a real, working setting — see
	// the field's doc.
	// Node identity defaults (ADR-0027 Phase A): single local node na-1.
	// PublicHost/PublicIP default to empty (legacy hostname behaviour).
	if c.NodeID == "" {
		c.NodeID = "na-1"
	}
	if c.Region == "" {
		c.Region = "na"
	}
	// Mode default + validation (ADR-0027 Phase B).
	if c.Mode == "" {
		c.Mode = "control"
	}
	if c.EdgeListen == "" {
		c.EdgeListen = "127.0.0.1:9092"
	}
	if c.EdgeEndpoint == "" {
		c.EdgeEndpoint = "127.0.0.1:9092"
	}
	if c.SessionReportInterval.Duration <= 0 {
		c.SessionReportInterval = duration{4 * time.Second}
	}
	if c.WakeRateMax == 0 {
		c.WakeRateMax = 30 // generous per-IP cold-wake budget (ADR-0033 layer B)
	}
	if c.WakeRateWindow.Duration <= 0 {
		c.WakeRateWindow = duration{10 * time.Minute}
	}
	if len(c.NetworkPortBindIPs) == 0 {
		c.NetworkPortBindIPs = []string{"127.0.0.1", "172.17.0.1"}
	}
	// Reject anything that could turn a network-port listener into a public
	// bind (fix wave 1 F2, review of task 5): network-port backends carry
	// forwarding-secret handshakes meant ONLY for docker0-reachable siblings
	// (Global Constraint of the phase-1b plan: never 0.0.0.0). An operator
	// entry of "0.0.0.0"/"::" binds every interface, and "" turns into ":port"
	// via net.JoinHostPort (also every interface) — either silently exposes a
	// backend meant to be node-local to the public internet.
	for _, raw := range c.NetworkPortBindIPs {
		if raw == "" {
			return config{}, fmt.Errorf("networkPortBindIps: entry must not be empty (net.JoinHostPort(\"\", port) binds ALL interfaces — never 0.0.0.0, see phase-1b plan's Global Constraints)")
		}
		ip := net.ParseIP(raw)
		if ip == nil {
			return config{}, fmt.Errorf("networkPortBindIps: %q is not a valid IP address", raw)
		}
		if ip.IsUnspecified() {
			return config{}, fmt.Errorf("networkPortBindIps: %q is unspecified and binds ALL interfaces — never 0.0.0.0/:: here (network-port backends must stay node-local, see phase-1b plan's Global Constraints)", raw)
		}
		if !(ip.IsLoopback() || ip.IsPrivate()) {
			return config{}, fmt.Errorf("networkPortBindIps: %q is a public/routable address — only loopback (127.0.0.1) or RFC1918-private (e.g. 172.17.0.1 docker0) IPs are allowed, so a network-port backend's forwarding-secret handshake never reaches the public internet (see phase-1b plan's Global Constraints)", raw)
		}
	}
	// Database provisioner defaults (Ф4): port 3306 when unset.
	if c.DataPlane.Database.PluginPort == 0 {
		c.DataPlane.Database.PluginPort = 3306
	}
	if err := c.validateCluster(); err != nil {
		return config{}, err
	}
	if err := c.validateProxyProtocol(); err != nil {
		return config{}, err
	}
	// Public API surface (ADR-0029). Config-gated: both listeners required together;
	// default the rate limit and SSE caps. Absent = not exposed.
	if c.PublicApi.GRPCListen != "" || c.PublicApi.HTTPListen != "" {
		if c.PublicApi.GRPCListen == "" || c.PublicApi.HTTPListen == "" {
			return config{}, fmt.Errorf("publicApi requires both grpcListen and httpListen")
		}
		if c.PublicApi.RateLimitPerMin == 0 {
			c.PublicApi.RateLimitPerMin = 120
		}
		if c.PublicApi.MaxConcurrentLogStreams == 0 {
			c.PublicApi.MaxConcurrentLogStreams = 3 // per-key SSE stream cap
		}
		if c.PublicApi.MaxStreamDuration.Duration == 0 {
			c.PublicApi.MaxStreamDuration = duration{30 * time.Minute} // max SSE lifetime
		}
		if c.PublicApi.TrustedProxyHops <= 0 {
			c.PublicApi.TrustedProxyHops = 1 // one trusted proxy hop (Caddy)
		}
	}
	if c.Limbo.MaxWait.Duration == 0 {
		c.Limbo.MaxWait.Duration = 180 * time.Second
	}
	if c.Limbo.MaxSessionsPerIP == 0 {
		c.Limbo.MaxSessionsPerIP = 5
	}
	if c.Limbo.MaxWait.Duration < 0 || c.Limbo.MaxSessionsPerIP < 0 {
		return c, fmt.Errorf("limbo: maxWait and maxSessionsPerIP must be >= 0")
	}
	// Fleet autoscaling provisions PAID cloud boxes automatically — refuse to
	// enable it without both spend guardrails set, so a config omission can never
	// become unbounded burst spend (the whole point of the feature is honest,
	// bounded capacity). Inert by default (Enabled=false).
	if c.Fleet.Enabled {
		if c.Fleet.BudgetCapUsdMonth <= 0 {
			return config{}, fmt.Errorf("fleet.budgetCapUsdMonth must be > 0 when fleet.enabled is true (guardrail against unbounded burst spend)")
		}
		if c.Fleet.MaxNodesPerRegion <= 0 {
			return config{}, fmt.Errorf("fleet.maxNodesPerRegion must be > 0 when fleet.enabled is true (guardrail against runaway provisioning)")
		}
	}
	// Capacity-buffer monitor is alert-only (never provisions), but a silently
	// zeroed threshold would mean it monitors nothing while claiming to be
	// enabled — honest fail-fast instead.
	if c.CapacityBuffer.Enabled {
		if c.CapacityBuffer.MinFreeCores <= 0 || c.CapacityBuffer.MinFreeRamMB <= 0 || c.CapacityBuffer.SustainedFor.Duration <= 0 {
			return config{}, fmt.Errorf("capacityBuffer.enabled=true requires positive minFreeCores, minFreeRamMB and sustainedFor")
		}
		// Contention detector defaults, applied here for the same reason
		// memWatch's are (below): a config that only sets the capacity
		// thresholds must still get a working detector, not a zeroed one.
		// busyFraction is a FRACTION of usable cores. Above 1 it can only fire
		// when containers burst past the whole usable ceiling into the
		// reservation headroom — not what this alert is for, and
		// indistinguishable from a typo; below 0 is nonsense. Both are
		// rejected rather than silently clamped.
		if c.CapacityBuffer.Contention.BusyFraction < 0 || c.CapacityBuffer.Contention.BusyFraction > 1 {
			return config{}, fmt.Errorf("capacityBuffer.contention.busyFraction must be in [0, 1], got %v", c.CapacityBuffer.Contention.BusyFraction)
		}
		if c.CapacityBuffer.Contention.BusyFraction == 0 {
			c.CapacityBuffer.Contention.BusyFraction = 0.8
		}
		// A negative throttlePct is not "off": it is a threshold BELOW the -1
		// the wire uses for "no throttle figure", so every unknown reading
		// would clear the `> threshold` test and page the operator about nodes
		// nobody measured. 0/absent still means "use the default".
		if c.CapacityBuffer.Contention.ThrottlePct < 0 {
			return config{}, fmt.Errorf("capacityBuffer.contention.throttlePct must be >= 0 (0 = default 5), got %v", c.CapacityBuffer.Contention.ThrottlePct)
		}
		if c.CapacityBuffer.Contention.ThrottlePct == 0 {
			c.CapacityBuffer.Contention.ThrottlePct = 5
		}
		if c.CapacityBuffer.Contention.SustainedFor.Duration <= 0 {
			c.CapacityBuffer.Contention.SustainedFor.Duration = 5 * time.Minute
		}
		if c.CapacityBuffer.Contention.AlertCooldown.Duration <= 0 {
			c.CapacityBuffer.Contention.AlertCooldown.Duration = time.Hour
		}
	}
	// memWatch is alert-only (never touches a running server), but a silently
	// zeroed threshold would alert on every sample instead of monitoring
	// anything meaningful — honest fail-fast instead, same shape as
	// capacityBuffer above.
	if c.MemWatch.Enabled {
		if c.MemWatch.MinHeadroomMB <= 0 || c.MemWatch.Sustain.Duration <= 0 {
			return config{}, fmt.Errorf("memWatch.enabled=true requires positive minHeadroomMB and sustain")
		}
		// MinHeadroomPercent 0 is valid (pure floor, today's behavior). A
		// negative percent is nonsensical, and a percent >= 100 asks for a
		// threshold at or above the whole container limit — that headroom
		// can never be observed, so it would either never fire or (at
		// exactly 100) always fire; either way it's a broken monitor, not a
		// stricter one, so fail fast at startup instead of silently.
		if c.MemWatch.MinHeadroomPercent < 0 || c.MemWatch.MinHeadroomPercent >= 100 {
			return config{}, fmt.Errorf("memWatch.minHeadroomPercent must be in [0, 100), got %v", c.MemWatch.MinHeadroomPercent)
		}
		if c.MemWatch.Interval.Duration <= 0 {
			c.MemWatch.Interval.Duration = time.Minute
		}
		if c.MemWatch.LogInterval.Duration <= 0 {
			c.MemWatch.LogInterval.Duration = 10 * time.Minute
		}
		if c.MemWatch.Cooldown.Duration <= 0 {
			c.MemWatch.Cooldown.Duration = 6 * time.Hour
		}
	}
	// Rebalance (dry-run rollout, task 12): defaults apply UNCONDITIONALLY,
	// not gated behind Enabled like capacityBuffer/memWatch's thresholds
	// above — enabled defaults to false, but a config that only ever runs
	// dormant today must still validate cleanly, so flipping enabled:true
	// later never surfaces a value that was silently tolerated while
	// dormant. See rebalanceConfig's doc for the field meanings.
	if c.Rebalance.Interval.Duration == 0 {
		c.Rebalance.Interval.Duration = 10 * time.Minute
	}
	if c.Rebalance.ActiveWindow.Duration == 0 {
		c.Rebalance.ActiveWindow.Duration = 168 * time.Hour
	}
	if c.Rebalance.OwnerWindow.Duration == 0 {
		c.Rebalance.OwnerWindow.Duration = 72 * time.Hour
	}
	if c.Rebalance.Buffer == 0 {
		c.Rebalance.Buffer = 0.15
	}
	if c.Rebalance.MinGain == 0 {
		c.Rebalance.MinGain = 0.05
	}
	if c.Rebalance.MaxMoveMB == 0 {
		c.Rebalance.MaxMoveMB = 20480
	}
	if c.Rebalance.ServerCooldown.Duration == 0 {
		c.Rebalance.ServerCooldown.Duration = 168 * time.Hour
	}
	if c.Rebalance.MaxMovesPerTick == 0 {
		c.Rebalance.MaxMovesPerTick = 1
	}
	if c.Rebalance.MaxMovesPerDay == 0 {
		c.Rebalance.MaxMovesPerDay = 5
	}
	if c.Rebalance.NoTargetAlertCooldown.Duration == 0 {
		c.Rebalance.NoTargetAlertCooldown.Duration = 6 * time.Hour
	}
	if c.Rebalance.Interval.Duration <= 0 {
		return config{}, fmt.Errorf("rebalance.interval must be > 0")
	}
	if c.Rebalance.Buffer < 0 || c.Rebalance.Buffer >= 1 {
		return config{}, fmt.Errorf("rebalance.buffer must be in [0, 1), got %v", c.Rebalance.Buffer)
	}
	if c.Rebalance.MinGain < 0 || c.Rebalance.MinGain >= 1 {
		return config{}, fmt.Errorf("rebalance.minGain must be in [0, 1), got %v", c.Rebalance.MinGain)
	}
	// A negative value here (as opposed to 0, which the defaults above
	// already normalize away) can only come from an explicit, nonsensical
	// config entry — left unchecked it silently turns the loop into a
	// permanent no-op while the startup log still claims "loop running in
	// DRY-RUN" (review of task 12, minor finding).
	if c.Rebalance.MaxMoveMB < 0 {
		return config{}, fmt.Errorf("rebalance.maxMoveMB must be >= 0, got %d", c.Rebalance.MaxMoveMB)
	}
	if c.Rebalance.MaxMovesPerTick < 0 {
		return config{}, fmt.Errorf("rebalance.maxMovesPerTick must be >= 0, got %d", c.Rebalance.MaxMovesPerTick)
	}
	if c.Rebalance.MaxMovesPerDay < 0 {
		return config{}, fmt.Errorf("rebalance.maxMovesPerDay must be >= 0, got %d", c.Rebalance.MaxMovesPerDay)
	}
	if c.Rebalance.ActiveWindow.Duration < 0 {
		return config{}, fmt.Errorf("rebalance.activeWindow must be >= 0, got %s", c.Rebalance.ActiveWindow.Duration)
	}
	if c.Rebalance.OwnerWindow.Duration < 0 {
		return config{}, fmt.Errorf("rebalance.ownerWindow must be >= 0, got %s", c.Rebalance.OwnerWindow.Duration)
	}
	if c.Rebalance.ServerCooldown.Duration < 0 {
		return config{}, fmt.Errorf("rebalance.serverCooldown must be >= 0, got %s", c.Rebalance.ServerCooldown.Duration)
	}
	if c.Rebalance.NoTargetAlertCooldown.Duration < 0 {
		return config{}, fmt.Errorf("rebalance.noTargetAlertCooldown must be >= 0, got %s", c.Rebalance.NoTargetAlertCooldown.Duration)
	}
	if bf := c.DataPlane.BurstFactor; bf != 0 && bf < 1.0 {
		return config{}, fmt.Errorf("dataPlane.burstFactor must be 0 (off) or >= 1.0, got %v", bf)
	}
	if c.DataPlane.HeapMetrics.Enabled {
		h := c.DataPlane.HeapMetrics
		if h.AgentJar == "" || h.ConfigFile == "" {
			return config{}, fmt.Errorf("dataPlane.heapMetrics: agentJar and configFile are required when enabled")
		}
		if h.PortOffset <= 0 {
			return config{}, fmt.Errorf("dataPlane.heapMetrics.portOffset must be > 0 when enabled")
		}
		if filepath.Dir(h.AgentJar) != filepath.Dir(h.ConfigFile) {
			return config{}, fmt.Errorf("dataPlane.heapMetrics: agentJar and configFile must sit in the same directory (one read-only mount)")
		}
		// Runs here, not next to the other port validators above, because it must
		// see the FINAL extra-port defaults, networkPortRange and externalPortRange
		// (all applied earlier in this function).
		if err := c.validateHeapPortBand(); err != nil {
			return config{}, err
		}
	}
	// Custom domains (spec 2026-09-08-custom-domains-design.md). Defaults
	// apply UNCONDITIONALLY (same shape as Rebalance above) — the feature is
	// gated by plan, not by whether this block was ever configured.
	if c.CustomDomains.MaxPerServer == 0 {
		c.CustomDomains.MaxPerServer = 3
	}
	if c.CustomDomains.MaxPerServer < 0 {
		return config{}, fmt.Errorf("customDomains.maxPerServer must be >= 0, got %d", c.CustomDomains.MaxPerServer)
	}
	if c.CustomDomains.FailuresBeforeDemote == 0 {
		c.CustomDomains.FailuresBeforeDemote = 3
	}
	if c.CustomDomains.FailuresBeforeDemote < 0 {
		return config{}, fmt.Errorf("customDomains.failuresBeforeDemote must be >= 0, got %d", c.CustomDomains.FailuresBeforeDemote)
	}
	if c.CustomDomains.CheckInterval.Duration == 0 {
		// 6h, not 24h (task 6 review, finding 3): failuresBeforeDemote=3 at a
		// 24h interval needs ~72h of UNINTERRUPTED process uptime to ever
		// demote anything, against an in-memory counter that resets on every
		// restart — and this repo ships several releases a week. At 24h the
		// unbind half of this loop could go months without ever actually
		// firing in production. 6h keeps the "consecutive" requirement
		// meaningful (still not a hair-trigger — 3 checks 6h apart is 12-18h
		// of real, repeated evidence) while making it plausible a release
		// cadence doesn't outrun the counter forever. See domainFailures'
		// doc on Service for the other half of this fix (seeding the streak
		// from persisted evidence across a restart).
		c.CustomDomains.CheckInterval.Duration = 6 * time.Hour
	}
	if c.CustomDomains.CheckInterval.Duration < 0 {
		return config{}, fmt.Errorf("customDomains.checkInterval must be >= 0, got %s", c.CustomDomains.CheckInterval.Duration)
	}
	if err := c.Assistant.validate(); err != nil {
		return config{}, err
	}
	return c, nil
}

func loadConfig(path string) (config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return config{}, err
	}
	var c config
	if err := yaml.Unmarshal(raw, &c); err != nil {
		return config{}, err
	}
	c, err = validateLoaded(c)
	if err != nil {
		return config{}, err
	}
	// Logged, not rejected — see statsIntervalHeadlineWarning. Both modes that
	// poll tick stats (control and agent) load their config through here, so
	// one call covers every node that can produce the diluted headline.
	if w := statsIntervalHeadlineWarning(c.StatsInterval.Duration); w != "" {
		log.Printf("config: %s", w)
	}
	return c, nil
}

// validateCluster enforces mode-specific requirements for the cluster mTLS
// configuration (ADR-0027 Phase B).
//   - "agent" mode requires ClusterListen, Cluster.{CACert,Cert,Key}, and
//     Cluster.PeerEndpoint (the agent must know how to reach the control node).
//   - "control" mode is soft: cluster certs are only needed when remote agent
//     nodes are wired up (checked at dial time in Task 9, not here).
//   - "edge" mode requires EdgeEndpoint (the loopback addr of the node's EdgeService).
//   - Any value other than "control", "agent", or "edge" is rejected.
func (c config) validateCluster() error {
	switch c.Mode {
	case "control":
		// cluster certs optional in control mode
		return nil
	case "agent":
		if c.ClusterListen == "" {
			return fmt.Errorf("agent mode requires clusterListen (mTLS gRPC listener for cluster RPCs)")
		}
		if c.Cluster.CACert == "" || c.Cluster.Cert == "" || c.Cluster.Key == "" {
			return fmt.Errorf("agent mode requires cluster.caCert, cluster.cert and cluster.key")
		}
		if c.Cluster.PeerEndpoint == "" {
			return fmt.Errorf("agent mode requires cluster.peerEndpoint (control node cluster address)")
		}
		return nil
	case "edge":
		if c.EdgeEndpoint == "" {
			return fmt.Errorf("edge mode requires edgeEndpoint (loopback addr of the node's EdgeService)")
		}
		return nil
	case "frontproxy":
		if c.Cluster.CACert == "" || c.Cluster.Cert == "" || c.Cluster.Key == "" {
			return fmt.Errorf("frontproxy mode requires cluster.caCert, cluster.cert and cluster.key")
		}
		if c.Cluster.PeerEndpoint == "" {
			return fmt.Errorf("frontproxy mode requires cluster.peerEndpoint (control node cluster address)")
		}
		if c.Frontproxy.Region == "" {
			return fmt.Errorf("frontproxy mode requires frontProxy.region")
		}
		if c.Frontproxy.NodeEdgePort <= 0 {
			return fmt.Errorf("frontproxy mode requires frontProxy.nodeEdgePort > 0")
		}
		if c.Listen == "" {
			return fmt.Errorf("frontproxy mode requires listen (public Minecraft port)")
		}
		return nil
	default:
		return fmt.Errorf("invalid mode %q: must be \"control\", \"agent\", \"edge\", or \"frontproxy\"", c.Mode)
	}
}

// RegionlessHostnames reports whether region-less <id>.<domain> addressing is
// fully configured: the apex domain AND both Cloudflare credentials must be set,
// so the primary hostname form only switches when a real DNS record will back it.
func (c config) RegionlessHostnames() bool {
	return c.Domain != "" && c.CloudflareZoneID != "" && c.CloudflareAPIToken != ""
}

// portRangeOverlaps reports whether inclusive integer ranges [aFrom,aTo] and
// [bFrom,bTo] share at least one port.
func portRangeOverlaps(aFrom, aTo, bFrom, bTo int) bool {
	return aFrom <= bTo && bFrom <= aTo
}

// validateNetworkPortRange checks dataPlane.networkPortRange (ADR-0050 phase
// 1b) is well-formed and clear of every OTHER port range this same
// dataPlaneConfig already carves out: the game port range [portFrom,portTo],
// the derived rcon band, and the derived extra-ports envelope (the widest
// span across every slot 0..maxExtraPortsPerServer-1). Called from
// validateLoaded AFTER the extra-port defaults have been applied to
// c.DataPlane, so it reads fresh values directly off c.DataPlane rather than
// a possibly-stale local copy.
func (c config) validateNetworkPortRange() error {
	npr := c.DataPlane.NetworkPortRange
	if npr.From <= 0 || npr.From > npr.To {
		return fmt.Errorf("dataPlane.networkPortRange: from must be > 0 and <= to (got [%d,%d])", npr.From, npr.To)
	}
	// keep the whole range below the Linux ephemeral range (32768) to avoid
	// colliding with outbound sockets — same motive as the extra-ports
	// envelope guard above (fix-wave-1, finding F1: task 5's listeners bind
	// these ports for real, unlike the derived-not-allocated extra-port
	// bands, so this collision is not just theoretical).
	if npr.To >= 32768 {
		return fmt.Errorf("dataPlane.networkPortRange [%d,%d] reaches %d which is in the ephemeral range (>=32768); lower the range", npr.From, npr.To, npr.To)
	}
	dp := c.DataPlane
	gameFrom, gameTo := dp.PortFrom, dp.PortTo
	if portRangeOverlaps(npr.From, npr.To, gameFrom, gameTo) {
		return fmt.Errorf("dataPlane.networkPortRange [%d,%d] overlaps the game port range [%d,%d]", npr.From, npr.To, gameFrom, gameTo)
	}
	rconFrom, rconTo := dp.PortFrom+dp.RconPortOffset, dp.PortTo+dp.RconPortOffset
	if portRangeOverlaps(npr.From, npr.To, rconFrom, rconTo) {
		return fmt.Errorf("dataPlane.networkPortRange [%d,%d] overlaps the rcon port range [%d,%d]", npr.From, npr.To, rconFrom, rconTo)
	}
	if dp.MaxExtraPortsPerServer > 0 {
		extraFrom := dp.PortFrom + dp.ExtraPortBaseOffset
		extraTo := dp.PortTo + dp.ExtraPortBaseOffset + (dp.MaxExtraPortsPerServer-1)*dp.ExtraPortStride
		if portRangeOverlaps(npr.From, npr.To, extraFrom, extraTo) {
			return fmt.Errorf("dataPlane.networkPortRange [%d,%d] overlaps the extra-ports envelope [%d,%d]", npr.From, npr.To, extraFrom, extraTo)
		}
	}
	return nil
}

// networkPortRange returns the node-local Velocity edge port band
// AttachServerToNetwork allocates from (ADR-0050 phase 1b), wired into
// api.Service via SetNetworkPortRange.
func (c config) networkPortRange() (int, int) {
	return c.DataPlane.NetworkPortRange.From, c.DataPlane.NetworkPortRange.To
}

// validateExternalPortRange checks dataPlane.externalPortRange (external
// backend port allocation, task 4) is well-formed and clear of every OTHER
// port range this same dataPlaneConfig carves out: the game port range
// [portFrom,portTo], the derived rcon band, the extra-ports envelope, and the
// network port range (dataPlane.networkPortRange) — reusing the same
// portRangeOverlaps helper validateNetworkPortRange uses, with the network
// range added as one more forbidden interval.
//
// THE SUBTLE DIVERGENCE — do not "fix" this by copying validateNetworkPortRange's
// `>= 32768` rejection: the network range is deliberately kept BELOW the Linux
// ephemeral port floor (32768) to avoid colliding with this node's own
// outbound sockets. The external range is deliberately the opposite — it
// lives ABOVE that floor by design (default 33000-33511), and the box that
// runs external-backend servers raises its own ephemeral floor to 33512 as an
// operational runbook step (a later task) specifically so these two bands
// never collide. Adding an `>= 32768` guard here would reject the documented
// default and every valid config.
func (c config) validateExternalPortRange() error {
	epr := c.DataPlane.ExternalPortRange
	if epr.From <= 0 || epr.From > epr.To {
		return fmt.Errorf("dataPlane.externalPortRange: from must be > 0 and <= to (got [%d,%d])", epr.From, epr.To)
	}
	dp := c.DataPlane
	gameFrom, gameTo := dp.PortFrom, dp.PortTo
	if portRangeOverlaps(epr.From, epr.To, gameFrom, gameTo) {
		return fmt.Errorf("dataPlane.externalPortRange [%d,%d] overlaps the game port range [%d,%d]", epr.From, epr.To, gameFrom, gameTo)
	}
	rconFrom, rconTo := dp.PortFrom+dp.RconPortOffset, dp.PortTo+dp.RconPortOffset
	if portRangeOverlaps(epr.From, epr.To, rconFrom, rconTo) {
		return fmt.Errorf("dataPlane.externalPortRange [%d,%d] overlaps the rcon port range [%d,%d]", epr.From, epr.To, rconFrom, rconTo)
	}
	if dp.MaxExtraPortsPerServer > 0 {
		extraFrom := dp.PortFrom + dp.ExtraPortBaseOffset
		extraTo := dp.PortTo + dp.ExtraPortBaseOffset + (dp.MaxExtraPortsPerServer-1)*dp.ExtraPortStride
		if portRangeOverlaps(epr.From, epr.To, extraFrom, extraTo) {
			return fmt.Errorf("dataPlane.externalPortRange [%d,%d] overlaps the extra-ports envelope [%d,%d]", epr.From, epr.To, extraFrom, extraTo)
		}
	}
	npr := dp.NetworkPortRange
	if portRangeOverlaps(epr.From, epr.To, npr.From, npr.To) {
		return fmt.Errorf("dataPlane.externalPortRange [%d,%d] overlaps the network port range [%d,%d]", epr.From, epr.To, npr.From, npr.To)
	}
	return nil
}

// validateHeapPortBand checks that the read-only JMX heap exporter's derived
// host-port band [portFrom+portOffset, portTo+portOffset] (ADR-0054) is clear
// of every OTHER port range this same dataPlaneConfig carves out — the same
// discipline validateNetworkPortRange and validateExternalPortRange apply, and
// for the same reason: this band is a REAL bound listener (docker publishes
// 127.0.0.1:<base+offset> per container), not a merely-derived address like the
// extra-port bands.
//
// Why this must exist at all: a collision does not degrade to "no heap metric",
// it makes ContainerStart fail with "port is already allocated" — the server
// does not boot. This arc's whole contract is that a heap problem costs the
// customer a tile, never a running server, so the one failure mode that breaks
// that contract is rejected at config load, before any container is created.
//
// Called from validateLoaded AFTER the extra-port defaults, networkPortRange
// and externalPortRange defaults are applied, so it reads final values off
// c.DataPlane.
func (c config) validateHeapPortBand() error {
	dp := c.DataPlane
	off := dp.HeapMetrics.PortOffset
	heapFrom, heapTo := dp.PortFrom+off, dp.PortTo+off
	if portRangeOverlaps(heapFrom, heapTo, dp.PortFrom, dp.PortTo) {
		return fmt.Errorf("dataPlane.heapMetrics.portOffset %d puts the exporter band [%d,%d] on the game port range [%d,%d]", off, heapFrom, heapTo, dp.PortFrom, dp.PortTo)
	}
	rconFrom, rconTo := dp.PortFrom+dp.RconPortOffset, dp.PortTo+dp.RconPortOffset
	if portRangeOverlaps(heapFrom, heapTo, rconFrom, rconTo) {
		return fmt.Errorf("dataPlane.heapMetrics.portOffset %d puts the exporter band [%d,%d] on the rcon port band [%d,%d]", off, heapFrom, heapTo, rconFrom, rconTo)
	}
	if dp.MaxExtraPortsPerServer > 0 {
		extraFrom := dp.PortFrom + dp.ExtraPortBaseOffset
		extraTo := dp.PortTo + dp.ExtraPortBaseOffset + (dp.MaxExtraPortsPerServer-1)*dp.ExtraPortStride
		if portRangeOverlaps(heapFrom, heapTo, extraFrom, extraTo) {
			return fmt.Errorf("dataPlane.heapMetrics.portOffset %d puts the exporter band [%d,%d] on the extra-ports envelope [%d,%d]", off, heapFrom, heapTo, extraFrom, extraTo)
		}
	}
	npr := dp.NetworkPortRange
	if portRangeOverlaps(heapFrom, heapTo, npr.From, npr.To) {
		return fmt.Errorf("dataPlane.heapMetrics.portOffset %d puts the exporter band [%d,%d] on the network port range [%d,%d]", off, heapFrom, heapTo, npr.From, npr.To)
	}
	epr := dp.ExternalPortRange
	if portRangeOverlaps(heapFrom, heapTo, epr.From, epr.To) {
		return fmt.Errorf("dataPlane.heapMetrics.portOffset %d puts the exporter band [%d,%d] on the external port range [%d,%d]", off, heapFrom, heapTo, epr.From, epr.To)
	}
	// Unlike externalPortRange (which lives above the floor by design, on boxes
	// that raise their own ephemeral floor), the heap band has no such runbook
	// step behind it — keep it below 32768 so it can't fight this node's own
	// outbound sockets.
	if heapTo >= 32768 {
		return fmt.Errorf("dataPlane.heapMetrics.portOffset %d puts the exporter band [%d,%d] in the ephemeral range (>=32768); lower the offset", off, heapFrom, heapTo)
	}
	return nil
}

// externalBackendPortRange returns the node-local public port band
// external-backend servers allocate their public listener from (task 4),
// wired into api.Service via Service.SetExternalBackendPortRange (task 5).
func (c config) externalBackendPortRange() (int, int) {
	return c.DataPlane.ExternalPortRange.From, c.DataPlane.ExternalPortRange.To
}

// cpuTiers builds the sorted lifecycle.CPUTiers table from config. Empty/absent
// → nil table (every server falls back to dataPlane.cpusPerServer).
func (c config) cpuTiers() lifecycle.CPUTiers {
	if len(c.DataPlane.CPUTiers) == 0 {
		return nil
	}
	out := make(lifecycle.CPUTiers, 0, len(c.DataPlane.CPUTiers))
	for _, t := range c.DataPlane.CPUTiers {
		out = append(out, lifecycle.CPUTier{RamMB: t.RamMB, CPUs: t.baseline(), Burst: t.Burst})
	}
	return out.Sorted()
}

// defaultDiskTiers is the built-in per-RAM-tier disk cap table (MB), used when
// dataPlane.diskTiers is absent. Disk scales with the tier the customer bought
// (per-server-disk-quota). Override per-server via the admin disk-quota control.
var defaultDiskTiers = lifecycle.DiskTiers{
	{RamMB: 2048, DiskMB: 10240},
	{RamMB: 4096, DiskMB: 15360},
	{RamMB: 8192, DiskMB: 25600},
	{RamMB: 16384, DiskMB: 51200},
	{RamMB: 24576, DiskMB: 76800},
	{RamMB: 32768, DiskMB: 102400},
}

// diskTiers builds the sorted lifecycle.DiskTiers table from config. Empty/absent
// → the built-in defaultDiskTiers.
func (c config) diskTiers() lifecycle.DiskTiers {
	if len(c.DataPlane.DiskTiers) == 0 {
		return defaultDiskTiers.Sorted()
	}
	out := make(lifecycle.DiskTiers, 0, len(c.DataPlane.DiskTiers))
	for _, t := range c.DataPlane.DiskTiers {
		out = append(out, lifecycle.DiskTier{RamMB: t.RamMB, DiskMB: t.DiskMB})
	}
	return out.Sorted()
}

// profileFor returns the image profile for serverType: dataPlane.imageProfiles
// (yaml) takes precedence over defaultImageProfiles. ok=false means
// serverType has no profile — the caller keeps using the legacy
// itzg/minecraft-server container path unchanged.
func (c config) profileFor(serverType string) (ImageProfile, bool) {
	if p, ok := c.DataPlane.ImageProfiles[serverType]; ok {
		return ImageProfile{
			Image:           p.Image,
			GamePort:        p.GamePort,
			DataMount:       p.DataMount,
			NoRcon:          p.NoRcon,
			DefaultMemoryMB: p.DefaultMemoryMB,
			PinEnv:          p.PinEnv,
		}, true
	}
	p, ok := defaultImageProfiles[serverType]
	return p, ok
}
