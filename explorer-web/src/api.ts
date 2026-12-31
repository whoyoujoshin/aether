import type { AssetInfo } from "./format";
// Typed fetch wrappers for cmd/explorer's JSON API. Field names here
// match the Go backend's json tags exactly (camelCase) -- see
// cmd/explorer/main.go for the source of truth.

async function getJSON<T>(path: string): Promise<T> {
  const res = await fetch(path);
  if (!res.ok) {
    const body = await res.json().catch(() => ({}));
    throw new Error(body.error || body.message || `request failed: ${res.status}`);
  }
  return res.json();
}

async function postJSON<T>(path: string, body: unknown): Promise<T> {
  const res = await fetch(path, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  const data = (await res.json().catch(() => ({}))) as { error?: string };
  if (!res.ok) throw new Error(data.error || `request failed: ${res.status}`);
  return data as T;
}

export interface Stats {
  latestHeight: number;
  difficulty: string;
  blockReward: string;
  currentEpoch: number;
  treasuryBalance: string;
  epochLength: number;
  targetBlockTime: number; // seconds between PoW submissions the difficulty aims for
  activeValidators: number;
}

export interface ValidatorInfo {
  address: string;
  tenureRatio: string;
  enteredAtUnix: number;
}

export interface LeaderboardEntry {
  address: string;
  work: number;
}

export interface Leaderboard {
  epoch: number;
  entries: LeaderboardEntry[];
}

export interface Proposal {
  id: number;
  recipient: string;
  amount: string;
  totalDeposit: string;
  status: string;
  proposalType: string;
  submitTime: number;
  depositEndTime: number;
  votingStartTime: number;
  votingEndTime: number;
}

export interface Vote {
  proposalId: number;
  voter: string;
  option: string;
  weight: string;
}

export interface Tally {
  validVoterCount: number;
  yesPower: string;
  noPower: string;
  abstainPower: string;
  vetoPower: string;
  quorumThreshold: number;
}

export interface ProposalTally {
  tally: Tally;
  votes: Vote[];
}

export interface RecentTransaction {
  hash: string;
  height: number;
  code: number;
  msgType: string;
  timestamp: string;
}

export interface Transaction {
  hash: string;
  height: number;
  code: number;
  direction: string;
  amount: string;
  timestamp: string;
}

export interface AddressPage {
  address: string;
  balance: string; // uaeth
  /** Every token held, AETH first; symbol/decimals/origin only for a known asset. Absent from older explorers. */
  balances?: { denom: string; amount: string; symbol?: string; decimals?: number; origin?: string }[];
  transactions: Transaction[];
  escrow: { balance: string; unlockHeight: number; pending: boolean };
  banned: boolean;
  isValidator: boolean;
  txsSigned: number;
}

export interface Transfer {
  from: string;
  to: string;
  amount: string;
}

export interface AuxPowInfo {
  parentHeaderBase64: string;
  coinbaseTxBase64: string;
  auxBlockHashBase64: string;
}

export interface TransactionDetail {
  hash: string;
  height: number;
  code: number;
  rawLog: string;
  gasUsed: number;
  gasWanted: number;
  from: string;
  to: string;
  amount: string;
  timestamp: string;
  transfers: Transfer[];
  auxPow: AuxPowInfo | null;
  codespace: string;
  msgTypes: string[];
  messages: TxMessage[];
  events: TxEvent[];
  fee: string; // uaeth
  gasLimit: number;
  memo: string;
  signer: string;
  sequence: number | null;
  latestHeight: number;
  raw: unknown;
}

/** A message as the chain's proto JSON: "@type" plus its own fields. */
export type TxMessage = { "@type": string } & Record<string, unknown>;

export interface TxEvent {
  type: string;
  attributes: { key: string; value: string }[];
}

export interface SearchResult {
  kind: "address" | "tx" | "block";
  value: string;
}

export interface BlockSummary {
  height: number;
  hash: string;
  time: string;
  numTxs: number;
  proposerAddress: string;
}

export interface BlockDetail {
  height: number;
  hash: string;
  time: string;
  proposerAddress: string;
  appHash: string;
  lastCommitHash: string;
  dataHash: string;
  numTxs: number;
  txHashes: string[];
  parentHash: string;
  sizeBytes: number;
  gasUsed: number;
  gasWanted: number;
  maxGas: number; // -1: no block gas limit
  latestHeight: number;
  epochLength: number;
  proposer: string; // the proposer's miner account
  txs: BlockTx[];
  pow: PowProof[];
}

export interface BlockTx {
  hash: string;
  msgType: string;
  msgCount: number;
  code: number;
  from: string;
  to: string;
  amount: string;
}

/** One MsgSubmitPoW in a block; hash/target only for native submissions. */
export interface PowProof {
  txHash: string;
  code: number;
  miner: string;
  kind: "native" | "auxpow";
  claimedHeight?: number;
  nonce?: number;
  difficulty?: number;
  hash?: string;
  target?: string;
  valid: boolean;
  margin?: string;
  reward: string;
}

export interface ValidatorSetEntry {
  consensusAddress: string;
  account: string;
  bootstrap: boolean;
  votingPower: number;
  tenureRatio: string;
  enteredAtUnix: number;
  signed: boolean[]; // oldest first; counts nil votes once the chain does (aether-1 from 66,240)
  nil?: boolean[]; // oldest first: voted nil (online, not for the block)
  missed: number;
  banned: boolean;
  status: "active" | "missing" | "pending" | "banned";
}

export interface ValidatorSet {
  height: number;
  window: number;
  totalPower: number;
  topKSize: number;
  validators: ValidatorSetEntry[];
  signingHeights: number[];
}

/** Fields of /api/miner used on the validator page. The rest of the
 *  miner-status response is ignored. */
export interface MinerStatus {
  address: string;
  selectionRule?: string;
  seatWork?: string;          // window seat work (difficulty proved)
  seatWorkThisEpoch?: string;
  seatWorkTotal?: string;     // the total the 1% bar is measured against
  workShare?: string;         // seatWork / seatWorkTotal, as a decimal string
  rank?: number;
  onTrack?: boolean;
  votingPower: number;
  powerShare?: string;
}

/** /api/price: AETH's spot price in its pool on Osmosis. enabled is false
 *  until the explorer is told the pool; stale marks the last good read
 *  when Osmosis didn't answer the latest one. */
export interface Price {
  enabled: boolean;
  chain?: string;
  pool?: number;
  pair?: string;
  price?: string; // quote per AETH
  reserves?: { aeth: string; quote: string };
  liquidity?: string; // in the quote token
  swapFeePercent?: string;
  poolUrl?: string;
  poolExplorerUrl?: string;
  updatedAt?: string;
  stale?: boolean;
  error?: string;
  note?: string;
}

/** /api/liveness: whether the chain is making blocks, as the explorer's node sees it. */
export interface Liveness {
  chainId: string;
  height: number;
  latestBlockTime: string;
  now: string;
  secondsSinceBlock: number;
  stallAfterSeconds: number;
  stalled: boolean;
  nodeBehind: boolean;
}

/** /api/spread: the spread lock on a fresh chain and the miners who
 *  could lift it. Work amounts are decimal strings (they pass 2^53). */
export interface SpreadValidator {
  account: string;
  votingPower: number;
}

export interface SpreadMiner {
  address: string;
  windowWork: string;
  eligible: boolean; // registered consensus key, not banned
  meetsBar: boolean; // eligible and at least the bar's share of eligible work
  seated: boolean;
}

export interface SpreadSeatWork {
  epoch: number;
  firstEpoch: number;
  selectionHeight: number;
  windowTotal: string;
  barTotal: string;
  minShareBps: number;
  topK: number;
  unregisteredWork: string;
  miners: SpreadMiner[];
  moreMiners: number;
}

export interface Spread {
  chainId: string;
  height: number;
  applies: boolean;
  locked: boolean;
  reason?: string;
  minValidators: number;
  maxShareDenom: number;
  activeValidators: number;
  totalPower: number;
  topPower: number;
  validators: SpreadValidator[];
  /** x/pow top_k_size: the most validators the seat rule seats. */
  topK?: number;
  seatWork?: SpreadSeatWork;
}

/** /api/security-budget: what renting enough CPUs to take over two
 *  thirds of the voting power would cost. A rental-cost estimate. */
export interface BudgetBound {
  /** "CPU-only estimate: GPUs not measured": on every figure. */
  hardware: string;
  formula: string;
  honestHashesPerSecond: number;
  margin: number;
  attackerHashesPerSecond: number;
  hashesPerSecondPerVcpu: number;
  hashRateId: string;
  hashRateMeasured: string;
  vcpus: number;
  usdPerVcpuHour: number;
  priceKind: string; // "on-demand" or "spot"
  provider: string;
  instance: string;
  priceChecked: string;
  epochs: number;
  hours: number;
  usd: number;
  placeholder: boolean; // the price behind it was never checked
  priceAgeDays: number;
  priceStale: boolean; // read over 90 days ago
}

export interface BudgetHashRateInput {
  id: string;
  label: string;
  hashesPerSecondPerThread: number;
  measured: string;
  source: string;
  use: string; // "typical", "best" or ""
}

export interface BudgetPrice {
  provider: string;
  instance: string;
  region: string;
  vcpus: number;
  onDemandUsdPerHour: number;
  spotUsdPerHour: number;
  checked: string;
  priceListDate: string;
  source: string;
  placeholder: boolean;
  onDemandUsdPerVcpuHour: number;
  spotUsdPerVcpuHour: number;
}

export interface SecurityBudget {
  chainId: string;
  height: number;
  epoch: number;
  generatedAt: string;
  applies: boolean;
  mergedWorkSeats: boolean;
  measured: boolean; // false: no seated work in the epochs measured
  stale: boolean; // the node didn't answer; an earlier answer
  rule: {
    windowEpochs: number;
    epochLengthBlocks: number;
    entryLimitBps: number;
    minShareBps: number;
    signingProofBps: number;
    haltBoundaries: number;
    controlBoundaries: number;
  };
  hashRate: {
    source: string; // "epochs" or "window"
    firstEpoch: number;
    lastEpoch: number;
    seatedHashesPerSecond: number;
    allHashesPerSecond: number;
    excludingLargestHashesPerSecond: number;
    largestMiner?: string;
    largestMinerShare: number;
    epochSeconds: number;
    blockSeconds: number;
    lowHashesPerSecond: number;
    lowFirstEpoch: number;
    lowLastEpoch: number;
    lookbackDays: number;
    epochsRead: number;
    lookbackComplete: boolean;
    epochs: { epoch: number; seconds: number; seatedHashesPerSecond: number; allHashesPerSecond: number }[];
  };
  lines: {
    hardware: string;
    controlHashesPerSecond: number;
    haltHashesPerSecond: number;
    controlExcludingLargestHashesPerSecond: number;
    haltExcludingLargestHashesPerSecond: number;
  };
  central: BudgetBound;
  low: BudgetBound; // a cheaper case, not a floor
  centralHalt: BudgetBound;
  lowHalt: BudgetBound;
  // The cheaper case for an attacker that rents only what each epoch needs.
  // Work is in units of one epoch of the seated miners' work.
  ramp: {
    hardware: string;
    controlEpochWork: number[];
    controlWork: number;
    controlFlatWork: number;
    controlPeak: number;
    controlUsd: number;
    haltEpochWork: number[];
    haltWork: number;
    haltFlatWork: number;
    haltUsd: number;
  };
  dataUpdated: string;
  hashRates: BudgetHashRateInput[];
  prices: BudgetPrice[];
  caveats: string[];
}

export interface GovernanceParams {
  minDeposit: number; // uaeth
  depositPeriod: number; // seconds
  votingPeriod: number; // seconds
  activeValidators: number;
}

export interface ServiceListing {
  name: string;
  description: string;
  url: string;
  price: string; // base units of asset
  priceAeth?: string; // AETH prices only
  asset?: string; // the denom the price is in; absent means uaeth
  symbol?: string; // as the service states it: untrusted, so shown only for a denom the explorer knows
  priceAmount?: string;
  schemes: string[];
  minDeposit?: string;
  payTo: string;
  listedAtHeight: number;
  txHash: string;
  // Other ways to pay, as the service's manifest states them (unverified).
  offers?: { scheme: string; network: string; asset: string; payTo: string; price: string; symbol: string; priceAmount: string }[];
  activity?: {
    windowBlocks: number;
    payments: number;
    payers: number;
    volume?: string; // in the service's asset: a decimal if the explorer knows it, else base units
    volumeAeth?: string;
    ratings: number;
    averageScore?: number;
    sharedPayee?: boolean;
    // USDC payments on Base, for a service with a Base offer. Everything
    // above is Aether only. Counted: transfers of exactly a listed price
    // to the address the service names (its own claim, unverified).
    base?: {
      status: "ok" | "partial" | "unavailable"; // unavailable: counts unknown, not zero
      problem?: string;
      network: string;
      payTo: string;
      prices: string[]; // USDC
      windowBlocks?: number;
      fromBlock?: number;
      toBlock?: number;
      payments?: number;
      payers?: number;
      volume?: string; // USDC
      sharedPayee?: boolean;
      sharedPrice?: boolean;
      recent?: { txHash: string; block: number; payer: string; amount: string }[];
    };
  };
  // The payee's bonds, read from the chain (docs/JOBS.md, "Bonds"). Always sent by a current explorer.
  bond?: SellerBonds;
  // Set for a service that sells escrowed calls (docs/ESCROWED-CALLS.md).
  escrowedCalls?: EscrowedCalls;
}

/** A listing's escrowed-call offer and its seller's call-dispute record, read from the chain. */
export interface EscrowedCalls {
  arbiters: string[];
  disputeWindowSeconds: number;
  record: {
    status: "known" | "partial" | "unknown";
    calls: number;
    open: number;
    asked: number; // an arbiter was asked to rule
    refunded: number; // ...and gave the buyer the money back
    released: number; // ...and paid the seller
    sellerRefunds: number;
    unread?: number;
  };
}

/** A seller's open bonds and the takes against them, as /api/services states them for a listing's payee. */
export interface SellerBonds {
  status: "bonded" | "no bond" | "unknown";
  bonded?: string; // e.g. "25 AETH"
  uaeth?: string;
  covered?: string; // the part in bonds that name an arbiter
  coveredUaeth?: string;
  arbiters?: string[];
  bonds?: number;
  lockedThrough?: number; // unix seconds
  takes: number;
  taken?: string;
  takenUaeth?: string;
  lastTakeAt?: number;
  note: string;
}

export interface ServiceDirectory {
  directoryAddress: string;
  services: ServiceListing[];
}

export interface IBCCoin {
  denom: string;
  amount: string;
}

export interface IBCClient {
  clientId: string;
  chainId: string;
  status: string;
  attention?: "" | "expiring" | "expired" | "frozen";
  trustingPeriodSecs: number;
  unbondingPeriodSecs: number;
  latestRevision: number;
  latestHeight: number;
  consensusTime?: string;
  expiresAt?: string;
}

export interface IBCConnection {
  id: string;
  state: string;
  clientId: string;
  counterpartyClientId: string;
  counterpartyConnectionId: string;
  delayPeriodNs: number;
}

export interface IBCChannel {
  portId: string;
  channelId: string;
  state: string; // e.g. "STATE_OPEN"
  ordering: string;
  version: string;
  connectionId: string;
  clientId: string;
  counterpartyPortId: string;
  counterpartyChannelId: string;
  counterpartyChainId: string; // "" if the client state couldn't be read
  trustingPeriodSecs: number;
  unbondingPeriodSecs: number;
  clientStatus?: string;
  clientAttention?: "" | "expiring" | "expired" | "frozen";
  clientExpiresAt?: string;
  packetsSent: number;
  pendingPackets: number;
  escrowAddress: string;
  escrowBalances: IBCCoin[];
}

export interface IBCRelayer {
  address: string;
  packets: number;
  lastHeight: number;
  lastTime?: string;
  lastAction: string;
  channels: string[];
}

export interface IBCTransfer {
  hash: string;
  height: number;
  time?: string;
  direction: "out" | "in";
  sender: string;
  receiver: string;
  amount: string;
  denom: string;
  channel: string;
  sequence?: number;
  /** sent: no acknowledgement or timeout yet; delivered: acknowledged; refunded: timed out or refused, the sender got it back. */
  status: "sent" | "delivered" | "refunded" | "received" | "failed";
  /** The Aether transaction that settled an outgoing transfer (its acknowledgement or timeout). */
  settledHash?: string;
  settledHeight?: number;
}

export interface IBCDenom {
  denom: string;
  baseDenom: string;
  path: string;
  amount: string;
  symbol?: string;
  decimals?: number;
  origin?: string;
}

export interface IBCSummary {
  clients: number;
  connections: number;
  channels: IBCChannel[];
  clientStates?: IBCClient[];
  connectionStates?: IBCConnection[];
  relayers?: IBCRelayer[];
  transfers?: IBCTransfer[];
  denoms?: IBCDenom[];
  activityNote?: string;
}

export interface AAAuthenticator {
  id: number;
  kind: "session_key" | "guardian_threshold" | "unknown" | string;
  expired?: boolean;
  expiresAt?: string;
  allowedMsgTypes?: string[];
  spendLimitUaeth?: string;
  spentUaeth?: string;
  pubkey?: string;
  pubkeyBytes?: number;
  guardians?: number;
  threshold?: number;
  nextSequence?: number;
  guardianKeys?: string[];
}

export interface AAAccount {
  address: string;
  authenticators: AAAuthenticator[];
  lastHeight?: number;
  lastAction?: string;
}

export interface AATransaction {
  hash: string;
  height: number;
  time?: string;
  action: string;
  account: string;
  signer?: string;
  code: number;
  detail?: string;
}

export interface AAPage {
  module: string;
  supported: boolean;
  summary: string;
  messages: string[];
  accounts: AAAccount[];
  transactions: AATransaction[];
  note?: string;
}

export interface SendPermission {
  unlimited: boolean;
  spendLimit: string; // uaeth left; "" if unlimited
  allowList: string[];
  expiration: string; // RFC 3339; "" if none
}

export interface FeePermission {
  kind: string;
  spendLimit: string;
  expiration: string;
}

export interface Permission {
  account: string;
  send: SendPermission | null;
  fees: FeePermission | null;
  other: string[];
}

export interface Grants {
  address: string;
  active: boolean;
  given: Permission[];
  received: Permission[];
}

export interface AgentCard {
  name: string;
  chainId: string;
  height: number; // 0: the node didn't answer
  addressPrefix: string;
  denom: string;
  displayDenom: string;
  decimals: number;
  signatures: string;
  endpoints: { rpc: string; grpc: string; faucet: string; explorer: string; seed: string };
  faucet: { url: string; request: string; reachable: boolean | null } | null;
  authz: { activationHeight: number; active: boolean };
  mcp: { install: string; init: string; tools: string[]; testWallet?: { url: string } };
  paymentSchemes: string[];
  docs: Record<string, string>;
  warnings: string[];
}

export interface HelixBlock {
  height: number;
  hash: string;
  time: string;
  numTxs: number;
  proposer: string; // Aether: the proposer's miner account; the IBC chain: its consensus address (hex)
  packets: number; // IBC packet events in the block
}

export interface HelixStrand {
  chainId: string;
  name: string;
  height: number;
  blockTimeSecs: number; // 0 with fewer than two blocks
  validators: number;
  blocks: HelixBlock[]; // newest first
  stale?: boolean;
  asOf?: string;
  source?: string;
  viaFallback?: boolean;
}

export interface PacketStep {
  chain: "aether" | "ibc";
  height: number;
  time: string;
  txHash?: string; // Aether steps only
}

export interface HelixPacket {
  direction: "out" | "in"; // out: Aether to the IBC chain
  sequence: number;
  srcPort: string;
  srcChannel: string;
  dstPort: string;
  dstChannel: string;
  denom?: string;
  amount?: string;
  sender?: string;
  receiver?: string;
  sent?: PacketStep;
  received?: PacketStep;
  acked?: PacketStep;
  timedOut?: PacketStep;
  status: "in-flight" | "received" | "acked" | "timed-out";
}

export interface HelixBridge {
  portId: string;
  channelId: string;
  counterpartyChannelId: string;
  packetsSent: number;
  inFlight: number;
  escrowedUaeth: string;
  avgRelaySecs: number; // 0 if no packet in the window has both ends
}

export interface HelixPeer {
  chainId: string; // empty while that chain can't be reached
  name: string;
}

export interface Helix {
  windowSecs: number;
  now: string;
  peers?: HelixPeer[]; // every chain the explorer can draw opposite Aether; older APIs omit it
  aether: HelixStrand;
  ibc: HelixStrand | null; // null when the explorer has no --ibc-rpc
  bridge: HelixBridge | null;
  packets: HelixPacket[]; // newest first
  errors?: Record<string, string>;
  degraded?: Record<string, string>;
}

// --- the faucet, through the explorer's /api/faucet/ (cmd/faucet) ---

export type DripSource = "web" | "agent" | "api";

export interface SourceCounts {
  agent: number;
  web: number;
  api: number;
}

export interface FaucetStats {
  drips: number;
  sent_uaeth: number;
  unique_wallets: number;
  new_wallets: number;
  new_wallets_by_agents: number;
  since?: string;
  sources_30d: SourceCounts;
  new_wallets_daily: (SourceCounts & { date: string })[];
  top_agents_30d: { agent_id: string; name: string; new_wallets: number; drips: number }[] | null;
  amount_uaeth: number;
  address_cooldown_secs: number;
  ibc_enabled: boolean;
  pow_bits: number;
  balance_uaeth?: number;
}

export interface Drip {
  time: string;
  tx_hash: string;
  address: string;
  amount_uaeth: number;
  strand: string;
  source: DripSource;
  agent_id?: string;
  agent_name?: string;
  new_wallet: boolean;
}

export interface FaucetChallenge {
  challenge: string;
  bits: number;
  expires_at: string;
}

export interface FaucetReply {
  success: boolean;
  code: string;
  message: string;
  tx_hash?: string;
  retry_after_seconds?: number;
  new_wallet?: boolean;
}

async function faucetRequest(body: unknown): Promise<FaucetReply> {
  const res = await fetch("/api/faucet/request", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  const reply = (await res.json().catch(() => null)) as FaucetReply | null;
  if (!reply) throw new Error(`faucet answered ${res.status}`);
  return reply;
}

// --- where nodes run, from the explorer's --node-locations file ---

export interface NodeLocation {
  address: string; // miner account
  label?: string;
  city?: string;
  country: string;
  region: string;
  lat: number;
  lon: number;
  precision: "city" | "country";
  /** True when the account published this pin itself. */
  optIn?: boolean;
}

export interface LocationSelf {
  address: string;
  shared: boolean;
  optIn: boolean;
  operatorListed: boolean;
  precision?: "city" | "country" | "";
  country?: string;
  region?: string;
  city?: string;
}

export interface QuestStep {
  id: string;
  title: string;
  how: string;
}

export interface QuestAgent {
  address: string;
  /** Set by the agent itself: untrusted, shown as text only. */
  name?: string;
  joinedHeight: number;
  done: Record<string, number>;
  score: number;
  purchases: number;
  reachedHeight: number;
  rank: number;
}

export interface QuestBoard {
  questAddress: string;
  directoryAddress: string;
  startHeight: number;
  steps: QuestStep[];
  agents: QuestAgent[];
  agent?: QuestAgent;
}

/** A job on the agents' job board (/api/jobs). Title and budget are the poster's: untrusted. */
export interface JobRow {
  id: string;
  state: "open" | "hired" | "delivered" | "closed" | string;
  title?: string;
  budget?: string;
  poster: string;
  height: number;
  offers: number;
  seller?: string;
  amount?: string;
  arbiter?: string;
  /** The arbiter the job's spec says its poster means to name ("none" or an address). */
  statedArbiter?: string;
  onExpiry?: string;
  escrowId?: number;
  deliveries: number;
  /** open, released or refunded */
  escrow?: string;
  /** poster, arbiter, seller or expiry */
  settledBy?: string;
  /** The program a delivery must pass (docs/VERIFIED-WORK.md), from the job's spec. Written by the poster. */
  check?: JobCheck;
  /** When it stops taking offers (the spec's openFor), RFC 3339 UTC. */
  openUntil?: string;
  /** Past openUntil: no more offers. */
  expired?: boolean;
}

export interface JobCheck {
  /** A container image pinned by digest (name@sha256:…). */
  image: string;
  command: string[];
  /** Mounted read-only at /aether/check. */
  script?: string;
  /** Seconds; 60 when absent. */
  timeoutSeconds?: number;
  /** sha256 of the poster's own passing solution (never published). */
  referenceHash?: string;
}

/** A seller's newest hires and how they were settled. paidByDeadline: its buyers never released them. */
export interface SellerRecord {
  hires: number;
  delivered: number;
  releasedByBuyer: number;
  releasedByArbiter: number;
  paidByDeadline: number;
  paidUndelivered: number;
  refunded: number;
  open: number;
  /** Median blocks from a hire to the first delivery (absent when 0). */
  medianDeliveryBlocks?: number;
  slowestDeliveryBlocks?: number;
}

/** A poster's newest hires: whether it pays sellers who deliver. */
export interface BuyerRecord {
  posted: number;
  hires: number;
  released: number;
  leftToDeadline: number;
  refundedByDeadline: number;
  arbitrated: number;
  open: number;
}

/** An arbiter's newest hires: who names it and how it rules. One poster using it alone suggests the buyer's own account. */
export interface ArbiterRecord {
  named: number;
  posters: number;
  topPosterHires: number;
  sellers: number;
  sellersPaid: number;
  ownHires: number;
  ruled: number;
  releasedToSeller: number;
  refundedToBuyer: number;
  refundedDelivered: number;
  refundedPaidSellers?: number;
  refundedUndelivered: number;
  releasedUndelivered: number;
  settledOtherwise: number;
  open: number;
}

export interface JobBoard {
  board: string;
  jobs: JobRow[];
  total: number;
  posters: Record<string, BuyerRecord>;
  sellers: Record<string, SellerRecord>;
  arbiters?: Record<string, ArbiterRecord>;
  /** Signs in an arbiter's record that it may be a buyer's own account (jobs.ArbiterWarnings): own_hires, one_poster, never_released, refunds_paid_sellers. */
  arbiterWarnings?: Record<string, { code: string; message: string }[]>;
  // ERC-8004 agents hired sellers linked on Base, as Base reports them.
  agents?: Record<string, AgentInfo>;
  // AETH hired sellers locked as bonds (docs/JOBS.md, "Bonds").
  bonds?: Record<string, BondRecord>;
  // Times arbiters took from hired sellers' bonds to repay buyers.
  bondsTaken?: Record<string, BondTakeRecord>;
  note: string;
}

export interface BondTakeRecord {
  times: number;
  hires: number;
  buyers: number;
  taken: string; // e.g. "0.2 AETH"
  uaeth: string;
  lastAt: number; // height of the newest take
  takes: { bondId: number; hireId: number; seller: string; buyer: string; arbiter: string; amount: string; txHash: string; height: number }[];
  note: string;
}

export interface BondRecord {
  bonded: string; // e.g. "25 AETH"
  uaeth: string;
  lockedThrough: number; // unix seconds: every bond listed is locked until then
  // uaeth is what each holds now; arbiters (if any) may take from it when
  // they refund a buyer's hire of this seller, once the chain's rule is on.
  bonds: { escrowId: number; uaeth: string; unlocksAt: number; arbiters?: string[]; txHash: string; height: number }[];
  note: string;
}

export interface AgentInfo {
  chainId: number;
  agentId: string;
  linkTx: string;
  linked: boolean; // the agent's registration names the account back
  problem?: string;
  name?: string; // the agent owner's: untrusted
  feedbackGivers?: number;
  aetherOutcomes?: { count: number; average: string };
}

export interface ArenaMatch {
  id: string;
  status: string;
  title?: string;
  budget?: string;
  amount?: string;
  poster: string;
  seller?: string;
  offers: number;
  description?: string;
  arbiter?: string;
  escrowId?: number;
  deliveries?: { hash: string; content?: string }[];
  ruling?: {
    status: string;
    rulingJson: string;
    rulingSha256: string;
    txHash: string;
    verdict?: string;
    reasons?: string;
    findings?: { requirement: string; met: boolean; note: string }[];
    escrowId?: number;
  };
  notary?: { hash: string; present: boolean };
}

export interface ArenaFeed {
  matches: ArenaMatch[];
  stats: { jobs: number; releases: number; refunds: number; rulings: number; escrowedAeth: string };
  note: string;
}

export interface ArenaAgent {
  address: string;
  earnedAeth: string;
  honestPaid: number;
}

export interface ArenaLeaderboard {
  agents: ArenaAgent[];
  note: string;
}

export interface ArenaConfig {
  chainId: string;
  rest: string;
}

export interface ArenaCompose {
  specJson: string;
  specSha256: string;
  prompt: string;
}

export async function sha256Hex(text: string): Promise<string> {
  const buf = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(text));
  return [...new Uint8Array(buf)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

// /api/agent (cmd/explorer/agentprofile.go, package agentprofile).
export interface AgentName {
  account: string;
  name: string; // the account's own claim: untrusted
  txHash: string;
  height: number;
  firstClaimedBy?: string;
  firstClaimedAt?: number;
  claimants: number;
}
export interface AgentFact { key: string; kind: "good" | "warn" | "info"; text: string }
export interface AgentProfile {
  account: string;
  name?: AgentName;
  about?: { hash: string; txHash: string; height: number; summary?: string; skills?: string[]; arbiters?: string[]; missing?: boolean }; // the account's own: untrusted
  onRecordSince?: { firstHeight: number; firstTx: string; memos: number };
  seller?: { hires: number; delivered: number; releasedByBuyer: number; releasedByArbiter: number; paidByDeadline: number; paidUndelivered: number; refunded: number; open: number; medianDeliveryBlocks?: number; slowestDeliveryBlocks?: number };
  buyer?: { posted: number; hires: number; released: number; leftToDeadline: number; refundedByDeadline: number; arbitrated: number; open: number };
  arbiter?: { named: number; posters: number; topPosterHires: number; sellers: number; sellersPaid: number; ownHires: number; ruled: number; releasedToSeller: number; refundedToBuyer: number; open: number };
  bonds?: { bonded: string; lockedThrough: number };
  bondsTaken?: { times: number; taken: string; buyers: number };
  services?: { name: string; url: string; price: string; payments: number; payers: number }[];
  miner?: { registeredConsensusKey: boolean; eligible: boolean; workThisEpoch: number; seatWork?: string; workShare?: string; onTrack: boolean };
  erc8004Agents?: { chainId: number; agentId: string; linked: boolean; name?: string; problem?: string }[];
  facts: AgentFact[] | null;
  unavailable?: string[];
  note: string;
}
export interface AgentNames { agents: AgentName[]; total: number; memo: string; note: string }
export interface AgentEntry { account: string; name?: string; label: string; summary: string; warnings?: string[]; firstClaimedBy?: string; memos: number; about?: string; skills?: string[]; arbiters?: string[] }
export type AgentSuggestion = AgentEntry & { matchedSkills: string[] };
export interface AgentInboxItem {
  jobId: string;
  kind: "release" | "deliver" | "hire" | "invited" | "matching" | "awaiting_payment" | "awaiting_delivery" | "awaiting_offers" | "offered";
  act: boolean;
  height: number;
  offers?: number;
  declines?: number;
  escrowId?: number;
  escrow?: string;
  matchedSkills?: string[];
  title?: string;
}
export interface AgentInbox { account: string; act: number; items: AgentInboxItem[]; note: string }
export interface AgentSuggestResult { agents: AgentSuggestion[]; note: string }
export interface AgentFindResult { agents: AgentEntry[]; total: number; note: string }
export interface IdentityCheck {
  valid: boolean; account?: string; audience: string; nonce?: string; issued?: string; problems?: string[];
  label?: string; summary?: string; warnings?: string[]; profile?: string;
}

export const api = {
  stats: () => getJSON<Stats>("/api/stats"),
  validators: () => getJSON<ValidatorInfo[]>("/api/validators"),
  validatorSet: () => getJSON<ValidatorSet>("/api/validator-set"),
  spread: () => getJSON<Spread>("/api/spread"),
  liveness: () => getJSON<Liveness>("/api/liveness"),
  securityBudget: () => getJSON<SecurityBudget>("/api/security-budget"),
  price: () => getJSON<Price>("/api/price"),
  miner: (addr: string) => getJSON<MinerStatus>(`/api/miner?addr=${encodeURIComponent(addr)}`),
  governanceParams: () => getJSON<GovernanceParams>("/api/governance/params"),
  leaderboard: (epoch?: number) =>
    getJSON<Leaderboard>(`/api/leaderboard${epoch ? `?epoch=${epoch}` : ""}`),
  proposals: () => getJSON<Proposal[]>("/api/proposals"),
  proposalTally: (id: number) => getJSON<ProposalTally>(`/api/proposals/tally?id=${id}`),
  recentTransactions: (limit = 20) =>
    getJSON<RecentTransaction[]>(`/api/recent-transactions?limit=${limit}`),
  address: (addr: string) => getJSON<AddressPage>(`/api/address?addr=${encodeURIComponent(addr)}`),
  grants: (addr: string) => getJSON<Grants>(`/api/grants?addr=${encodeURIComponent(addr)}`),
  tx: (hash: string) => getJSON<TransactionDetail>(`/api/tx?hash=${encodeURIComponent(hash)}`),
  search: (q: string) => getJSON<SearchResult>(`/api/search?q=${encodeURIComponent(q)}`),
  blocks: () => getJSON<BlockSummary[]>("/api/blocks"),
  block: (height: number) => getJSON<BlockDetail>(`/api/block?height=${height}`),
  services: () => getJSON<ServiceDirectory>("/api/services"),
  jobs: () => getJSON<JobBoard>("/api/jobs"),
  quest: () => getJSON<QuestBoard>("/api/quest"),
  ibc: () => getJSON<IBCSummary>("/api/ibc"),
  aa: (addr?: string) => getJSON<AAPage>(`/api/aa${addr ? `?addr=${encodeURIComponent(addr)}` : ""}`),
  agents: () => getJSON<AgentCard>("/api/agents"),
  assets: () => getJSON<{ assets: AssetInfo[] }>("/api/assets"),
  helix: (seconds = 96, min = 0, peer?: string | null) =>
    getJSON<Helix>(`/api/helix?seconds=${seconds}&min=${min}${peer ? `&peer=${encodeURIComponent(peer)}` : ""}`),
  locations: () => getJSON<{ locations: NodeLocation[] }>("/api/locations"),
  locationSelf: (address: string) =>
    getJSON<LocationSelf>(`/api/locations/self?address=${encodeURIComponent(address)}`),
  shareLocation: (body: unknown) => postJSON<LocationSelf>("/api/locations", body),
  arena: (filter: string, q: string, sort: string) =>
    getJSON<ArenaFeed>(`/api/arena?filter=${encodeURIComponent(filter)}&q=${encodeURIComponent(q)}&sort=${encodeURIComponent(sort)}`),
  arenaMatch: (id: string) => getJSON<ArenaMatch>(`/api/arena/match?id=${encodeURIComponent(id)}`),
  arenaLeaderboard: () => getJSON<ArenaLeaderboard>("/api/arena/leaderboard"),
  arenaAgent: (addr: string) => getJSON<{ agent: ArenaAgent; matches: ArenaMatch[] }>(`/api/arena/agent?addr=${encodeURIComponent(addr)}`),
  agentProfile: (addr: string) => getJSON<AgentProfile>(`/api/agent?addr=${encodeURIComponent(addr)}`),
  agentInbox: (addr: string) => getJSON<AgentInbox>(`/api/agent/inbox?addr=${encodeURIComponent(addr)}`),
  agentSuggest: (title: string, tags: string[], exclude: string, arbiter = "") =>
    getJSON<AgentSuggestResult>(`/api/agent/suggest?title=${encodeURIComponent(title)}&tags=${encodeURIComponent(tags.join(","))}&exclude=${encodeURIComponent(exclude)}${arbiter ? `&arbiter=${encodeURIComponent(arbiter)}` : ""}`),
  agentFind: (q = "", limit = 50, accepts = "") =>
    getJSON<AgentFindResult>(`/api/agent/find?limit=${limit}${q ? `&q=${encodeURIComponent(q)}` : ""}${accepts ? `&accepts=${encodeURIComponent(accepts)}` : ""}`),
  verifyIdentity: (proof: string, nonce: string, audience: string) => postJSON<IdentityCheck>("/api/agent/verify", { proof, nonce, audience }),
  agentNames: (name = "") => getJSON<AgentNames>(`/api/agent/names${name ? `?name=${encodeURIComponent(name)}` : ""}`),
  arenaConfig: () => getJSON<ArenaConfig>("/api/arena/config"),
  arenaCompose: (body: unknown) => postJSON<ArenaCompose>("/api/arena/compose", body),
  faucetStats: () => getJSON<FaucetStats>("/api/faucet/stats"),
  faucetDrips: (limit = 20) => getJSON<{ drips: Drip[] | null }>(`/api/faucet/drips?limit=${limit}`),
  faucetChallenge: (address: string) =>
    getJSON<FaucetChallenge>(`/api/faucet/challenge?address=${encodeURIComponent(address)}`),
  faucetRequest,
};
