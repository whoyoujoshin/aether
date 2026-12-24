import { useNetwork } from "../network";

export const POOL_URL = "https://pool.aethchain.org";
export const POOL_GUIDE =
  "https://github.com/whoyoujoshin/aether/blob/main/docs/MERGED-MINING.md";
/** MiningBoard's listing for this pool. The badge is a tracker link, not an endorsement. */
export const MININGBOARD_POOL_URL = "https://miningboard.com/pools/pool.aethchain.org";

/** Mainnet ASIC miners join merged mining at the public pool. */
export function MergedMiningCard() {
  const net = useNetwork();
  // Hide only once we know this explorer is not aether-1. Until then the
  // card stays up so a miner landing on the public site sees the pool.
  if (net.loaded && !net.mainnet) return null;

  return (
    <div className="card-glow card-pad merged-pool">
      <div className="eyebrow red">Scrypt ASIC or Litecoin miner</div>
      <h2 className="mine-h2">Merge-mine Aether at the public pool</h2>
      <p className="muted">
        Point an Antminer, Goldshell, Lucky Miner, or other Scrypt rig at{" "}
        <a href={POOL_URL} target="_blank" rel="noopener noreferrer">
          pool.aethchain.org
        </a>
        . The pool takes care of the Litecoin parent. Username is your Aether
        address plus a worker name. Merged work earns AETH and seats nobody on
        aether-1; validator seats follow native mining.
      </p>
      <dl className="merged-pool-settings">
        <div>
          <dt>Pool URL</dt>
          <dd className="mono">stratum+tcp://pool.aethchain.org:3333</dd>
        </div>
        <div>
          <dt>Solo URL</dt>
          <dd className="mono">stratum+tcp://pool.aethchain.org:3334</dd>
        </div>
        <div>
          <dt>Worker</dt>
          <dd className="mono">YOUR_AETHER_ADDRESS.rig1</dd>
        </div>
        <div>
          <dt>Password</dt>
          <dd className="mono">x</dd>
        </div>
      </dl>
      <div className="mine-row">
        <a className="btn-red" href={POOL_URL} target="_blank" rel="noopener noreferrer">
          Open Aether Pool
        </a>
        <a className="btn-outline" href={POOL_GUIDE} target="_blank" rel="noopener noreferrer">
          Join guide
        </a>
        <a
          className="merged-pool-mb"
          href={MININGBOARD_POOL_URL}
          target="_blank"
          rel="noopener noreferrer"
          title="Tracked on MiningBoard"
        >
          <img
            src="/miningboard-badge-dark.svg"
            alt="Tracked on MiningBoard"
            width={149}
            height={44}
          />
        </a>
      </div>
    </div>
  );
}
