import re
import threading
import time
from dataclasses import dataclass, field
from typing import List, Optional, Tuple, Union

from .amount import AETH, DENOM, Asset, Assets
from .fees import auto_fee_for, fee_for, parse_gas_prices
from .inflow_caps import INFLOW_CAPS_PATH, InflowCaps, decode_inflow_caps
from .keys import PUBKEY_BYTES, Key, is_address
from .networks import DEFAULT_NETWORK, RETIRED_TESTNET_CHAIN_ID, network_by_name, network_for_chain, usdc_with
from .proto import Writer, first, read_fields
from .rotation import ROTATION_QUERY_PATH, Rotation, decode_account_pubkey, decode_rotation, rotation_request, signs_for
from .rpc import Rpc, RpcError
from .tx import DEFAULT_GAS_LIMIT, MSG_SEND_TYPE_URL, SEND_AUTHORIZATION_TYPE_URL, SignedTx, build_send, build_tx, memo_of


@dataclass
class Transfer:
    sender: str
    recipient: str
    amount_uaeth: int  # amount, when denom is uaeth; 0 otherwise
    amount: int = 0  # in denom's base units
    denom: str = DENOM

    def __post_init__(self):
        if self.denom == DENOM and not self.amount:
            self.amount = self.amount_uaeth


@dataclass
class TransactionInfo:
    hash: str
    status: str  # pending | confirmed | failed
    height: Optional[int] = None
    code: Optional[int] = None
    codespace: str = ""
    log: str = ""
    memo: str = ""  # set by the sender: untrusted
    transfers: List[Transfer] = field(default_factory=list)


@dataclass
class IncomingPayment:
    hash: str
    height: int
    code: int
    sender: str
    amount_uaeth: int  # amount, when denom is uaeth; 0 otherwise
    memo: str  # set by the sender: untrusted
    amount: int = 0  # everything this transaction moved to the address in denom, in its base units
    denom: str = DENOM

    def __post_init__(self):
        if self.denom == DENOM and not self.amount:
            self.amount = self.amount_uaeth


@dataclass
class SendResult:
    hash: str
    status: str  # "pending" (accepted, not in a block yet), "failed", or "confirmed" (re-sent bytes already in a block)
    code: int
    log: str
    signed: SignedTx  # re-broadcast these exact bytes to retry without paying twice


def transfers(events, denom: str = DENOM) -> List[Transfer]:
    """The transfers of denom (default uaeth) in a transaction's events."""
    out = []
    for e in events:
        if e.get("type") != "transfer":
            continue
        a = {x["key"]: x["value"] for x in e.get("attributes", [])}
        for part in (a.get("amount") or "").split(","):
            m = re.fullmatch(r"([0-9]+)(.+)", part.strip())
            if not m or m.group(2) != denom:
                continue
            amount = int(m.group(1))
            out.append(Transfer(a.get("sender", ""), a.get("recipient", ""), amount if denom == DENOM else 0, amount, denom))
    return out


@dataclass
class SendGrant:
    """An x/authz permission to send from one account, as the chain stores it."""
    unlimited: bool  # a GenericAuthorization; otherwise spend_limit is what's left
    spend_limit_uaeth: int  # spend_limit, when denom is uaeth; 0 otherwise
    allow_list: List[str]  # if non-empty, the only recipients allowed
    expiration: Optional[int] = None  # Unix seconds; None if it never expires
    spend_limit: int = 0  # what's left in denom, in its base units
    denom: str = DENOM

    def __post_init__(self):
        if self.denom == DENOM and not self.spend_limit:
            self.spend_limit = self.spend_limit_uaeth


_GENERIC_AUTHORIZATION_TYPE_URL = "/cosmos.authz.v1beta1.GenericAuthorization"


def decode_send_grant(resp: bytes, denom: str = DENOM) -> Optional[SendGrant]:
    """Decodes a Query/Grants response for MsgSend, reading its limit in denom; None if it holds none."""
    grant = first(resp, 1)
    if not grant:
        return None
    auth = first(grant, 1)
    if not auth:
        return None
    type_url = first(auth, 1, b"").decode()
    value = first(auth, 2, b"")
    ts = first(grant, 2)
    expiration = first(ts, 1, 0) if ts is not None else None
    if type_url == _GENERIC_AUTHORIZATION_TYPE_URL:
        return SendGrant(True, 0, [], expiration, 0, denom)
    if type_url != SEND_AUTHORIZATION_TYPE_URL:
        raise ValueError(f"unsupported authorization type {type_url}")
    limit, allow = 0, []
    for f, _, v in read_fields(value):
        if f == 1 and first(v, 1, b"").decode() == denom:
            limit += int(first(v, 2, b"0").decode() or "0")
        elif f == 2:
            allow.append(v.decode())
    return SendGrant(False, limit if denom == DENOM else 0, allow, expiration, limit, denom)


class AetherClient:
    def __init__(self, rpc: Optional[str] = None, chain_id: Optional[str] = None, usdc_channel: Optional[str] = None,
                 usdc_path: Optional[str] = None, usdc_base_denom: Optional[str] = None,
                 usdc_issuer: Optional[str] = None, gas_price: str = "auto", tip: float = 1,
                 network: Optional[str] = None, light_client=None):
        """usdc_channel: Aether's end of its direct channel to Noble (e.g. "channel-3"); or usdc_path and
        usdc_base_denom for USDC that arrives another way (see usdc_for). With one, amounts may be in
        USDC ("5 USDC"); without, USDC is an unknown unit, never guessed at.

        network ("mainnet") fills in what isn't given: the chain ID, the public RPC, and the USDC
        (networks.py). With neither network nor chain_id, the client is on aether-1 (DEFAULT_NETWORK),
        through its public RPC unless rpc is given; a chain_id of a devnet needs its rpc.

        light_client (a LightClient, docs/LIGHT-CLIENT.md): balance, account_pub_key, signs_for and
        key_for then return only what is proven against the chain's signatures, not the node's word."""
        usdc = {k: v for k, v in (("usdc_channel", usdc_channel), ("usdc_path", usdc_path),
                                  ("usdc_base_denom", usdc_base_denom), ("usdc_issuer", usdc_issuer)) if v}
        if network:
            n = network_by_name(network)
        elif chain_id:
            n = network_for_chain(chain_id)
        else:
            n = DEFAULT_NETWORK
        if n:
            if chain_id and chain_id != n.chain_id:
                raise ValueError(f"network {n.name} is chain {n.chain_id}, but chain_id is {chain_id}")
            chain_id = n.chain_id
            rpc = rpc or n.rpc or None
            usdc = usdc_with(n, usdc_channel, usdc_path, usdc_base_denom, usdc_issuer)
        if not rpc:
            if chain_id == RETIRED_TESTNET_CHAIN_ID:
                network_by_name(chain_id)  # raises: retired
            raise ValueError(f"no public RPC for {n.name} yet: give rpc" if n else
                             "rpc is required for a chain with no public network")
        self.rpc = Rpc(rpc)
        self.chain_id = chain_id or DEFAULT_NETWORK.chain_id
        if light_client is not None and light_client.chain_id != self.chain_id:
            raise ValueError(f"the light client follows chain {light_client.chain_id}, this client is on {self.chain_id}")
        self.light_client = light_client
        # gas_price: "auto" pays the node's own minimum, or a price such as "0.0001uaeth"; tip
        # multiplies it (at least 1): 2 pays twice the minimum, ahead of those paying the minimum
        # when blocks are full.
        self.gas_price = gas_price
        self.tip = tip
        self._gas_prices = None  # (time, prices)
        self.assets = Assets(usdc.get("usdc_channel"), usdc.get("usdc_path"), usdc.get("usdc_base_denom"),
                             usdc.get("usdc_issuer"))
        # Sequences used but maybe not reported by the chain yet (a second
        # send within one block would otherwise reuse one).
        self._next_seq = {}
        # Picking a sequence, signing and broadcasting happen under this lock, so a miner's
        # finds (on their own thread) and payments never take the same sequence.
        self._seq_lock = threading.RLock()

    @classmethod
    def from_node(cls, rpc: str, chain_id: Optional[str] = None, **kwargs) -> "AetherClient":
        """A client whose chain ID is read from the node's /status. Use this on a
        devnet so paying a 402 doesn't fail with a cosmos:aether-1 mismatch.
        Other keyword arguments pass through to AetherClient. A chain_id given
        here must match the node."""
        if not rpc:
            raise ValueError("from_node needs rpc")
        found = Rpc(rpc).chain_id()
        if chain_id and chain_id != found:
            raise ValueError(f"the node at {rpc} is chain {found}, but chain_id is {chain_id}")
        network = kwargs.pop("network", None)
        if network:
            n = network_by_name(network)
            if n.chain_id != found:
                raise ValueError(f"network {n.name} is chain {n.chain_id}, but the node at {rpc} is {found}")
        return cls(rpc, found, **kwargs)

    def latest_height(self) -> int:
        return self.rpc.latest_height()

    def balance(self, address: str, asset: Union[Asset, str] = AETH) -> int:
        """Balance in the base units of asset (an Asset or a denom): uaeth by default."""
        denom = asset if isinstance(asset, str) else asset.denom
        if self.light_client is not None:
            return self.light_client.verify_balance(address, denom)
        resp = self.rpc.abci_query("/cosmos.bank.v1beta1.Query/Balance", Writer().string(1, address).string(2, denom).finish())
        coin = first(resp, 1, b"")
        return int(first(coin, 2, b"0").decode() or "0") if coin else 0

    def inflow_caps(self) -> InflowCaps:
        """The tokens other chains may send onto Aether and the room each has left (x/inflowcap).
        active is False on a chain without it yet."""
        try:
            return InflowCaps(active=True, caps=decode_inflow_caps(self.rpc.abci_query(INFLOW_CAPS_PATH, b"")))
        except RpcError as e:
            if "unknown query path" in str(e).lower():
                return InflowCaps(active=False)
            raise

    def balances(self, address: str) -> List[Tuple[Asset, int]]:
        """The balance of every asset this client knows, AETH first."""
        return [(a, self.balance(address, a)) for a in self.assets.list()]

    def account_pub_key(self, address: str) -> Optional[bytes]:
        """The ML-DSA-44 key stored on the account: what signs for it after a rotation.
        None if the account doesn't exist or has signed nothing yet. A node that
        can't answer raises (fail closed)."""
        if self.light_client is not None:
            return self.light_client.verify_account_key(address)
        try:
            resp = self.rpc.abci_query("/cosmos.auth.v1beta1.Query/AccountInfo", Writer().string(1, address).finish())
        except RpcError as e:
            if "not found" in str(e).lower():
                return None
            raise
        return decode_account_pubkey(resp)

    def signs_for(self, account: str, pubkey: bytes) -> bool:
        """Whether pubkey signs for account: the stored key, or the key the address
        hashes from while none is stored. Raises if the lookup fails. A key that
        isn't ML-DSA-44 does not sign, and isn't looked up."""
        if len(pubkey) != PUBKEY_BYTES:
            return False
        return signs_for(account, pubkey, self.account_pub_key(account))

    def key_for(self, key: Key, account: str) -> Key:
        """key, signing for account once a rotation has made it the key stored there: what sends
        from a rotated account (key.for_account), checked against the chain first. Raises
        ValueError if key doesn't sign for account now, for example while the rotation is pending."""
        if not self.signs_for(account, key.public_key):
            raise ValueError(f"key {key.key_address} doesn't sign for {account}: it isn't the key stored on that "
                             "account (is the rotation still pending?)")
        return key.for_account(account)

    def rotation(self, account: str) -> Rotation:
        """The account's rotation record: nonces, recovery set, pending changes, and the key stored on it."""
        return decode_rotation(self.rpc.abci_query(ROTATION_QUERY_PATH, rotation_request(account)))

    def account_info(self, address: str):
        """(account_number, sequence), or None if the account doesn't exist yet."""
        try:
            resp = self.rpc.abci_query("/cosmos.auth.v1beta1.Query/AccountInfo", Writer().string(1, address).finish())
        except RpcError as e:
            if "not found" in str(e).lower():
                return None
            raise
        info = first(resp, 1, b"")
        return first(info, 3, 0), first(info, 4, 0)

    def minimum_gas_prices(self):
        """The node's minimum gas prices (cosmos.base.node.v1beta1 Config), kept for a minute. A node
        that can't say (an older aetherd, which doesn't serve the query) is taken to ask nothing, and
        asked again next time: if it does ask a price, it refuses the transaction with "insufficient
        fees", which says so."""
        if self._gas_prices and time.time() - self._gas_prices[0] < 60:
            return self._gas_prices[1]
        try:
            resp = self.rpc.abci_query("/cosmos.base.node.v1beta1.Service/Config", b"")
            raw = first(resp, 1, b"")
            prices = parse_gas_prices(raw.decode() if isinstance(raw, (bytes, bytearray)) else str(raw or ""))
        except Exception:
            return []
        self._gas_prices = (time.time(), prices)
        return prices

    def fee(self, gas: int, denom: str = DENOM):
        """The fee (amount, denom) a transaction asking gas pays under this client's gas_price and
        tip, preferably in denom; None for no fee."""
        setting = (self.gas_price or "auto").strip()
        if setting in ("", "auto"):
            return auto_fee_for(self.minimum_gas_prices(), denom, gas, self.tip)
        return fee_for(parse_gas_prices(setting), denom, gas, self.tip)

    def send(self, key: Key, to: str, amount: str, memo: str = "", gas_limit: Optional[int] = None) -> SendResult:
        """Signs and broadcasts a payment; `amount` carries its unit ("1.5 AETH", or "5 USDC" when the
        client has a USDC set), and it sends that asset.
        Returns once the node accepts it -- call wait_for_transaction to confirm.
        To retry after an error without paying twice, rebroadcast(result.signed)."""
        if not is_address(to):
            raise ValueError(f'invalid recipient address "{to}"')
        asset, base = self.assets.parse(amount)
        if len(memo) > 256:
            raise ValueError("memo is limited to 256 characters")
        with self._seq_lock:
            info = self.account_info(key.address)
            if info is None:
                raise ValueError(f"account {key.address} doesn't exist on chain yet: fund it first")
            account_number, chain_seq = info
            sequence = max(chain_seq, self._next_seq.get(key.address, 0))
            gas = gas_limit or DEFAULT_GAS_LIMIT
            signed = build_send(key, chain_id=self.chain_id, account_number=account_number, sequence=sequence, to=to,
                                amount_uaeth=base, denom=asset.denom, memo=memo, gas_limit=gas, fee=self.fee(gas, asset.denom))
            r = self.rebroadcast(signed)
            if r.status != "failed":
                self._next_seq[key.address] = sequence + 1
            return r

    def send_grant(self, granter: str, grantee: str, denom: str = DENOM) -> Optional["SendGrant"]:
        """The permission granter gave grantee to send from its account (x/authz), with its limit in
        denom, or None if there's none (never granted, revoked, used up or expired)."""
        req = Writer().string(1, granter).string(2, grantee).string(3, MSG_SEND_TYPE_URL).finish()
        try:
            resp = self.rpc.abci_query("/cosmos.authz.v1beta1.Query/Grants", req)
        except RpcError as e:
            if "not found" in str(e).lower():
                return None
            raise
        return decode_send_grant(resp, denom)

    def sign_and_broadcast(self, key: Key, msgs, memo: str = "", gas_limit: Optional[int] = None,
                           no_fee: bool = False) -> SendResult:
        """Signs and broadcasts a transaction carrying msgs from key's account. Like send, for any messages.
        no_fee: send it with no fee, as a lone native mining find (MsgSubmitPoW) may be: every node
        takes one with valid proof of work fee-free."""
        with self._seq_lock:
            info = self.account_info(key.address)
            if info is None:
                raise ValueError(f"account {key.address} doesn't exist on chain yet: fund it first")
            account_number, chain_seq = info
            sequence = max(chain_seq, self._next_seq.get(key.address, 0))
            gas = gas_limit or DEFAULT_GAS_LIMIT
            signed = build_tx(key, msgs, chain_id=self.chain_id, account_number=account_number, sequence=sequence, memo=memo,
                              gas_limit=gas, fee=None if no_fee else self.fee(gas))
            r = self.rebroadcast(signed)
            if r.status != "failed":
                self._next_seq[key.address] = sequence + 1
            return r

    def rebroadcast(self, signed: SignedTx) -> SendResult:
        """(Re)broadcasts already-signed bytes: the chain includes them at most once.
        When the node already knows them (cache, mempool or a block), reports
        where they actually stand instead of an error."""
        try:
            r = self.rpc.broadcast_sync(signed.tx_bytes)
        except RpcError as e:
            if "already exists in cache" not in str(e).lower():
                raise
            return self._known(signed, 19, str(e))
        code, codespace, log = r.get("code", 0), r.get("codespace", ""), r.get("log", "")
        if code == 0:
            return SendResult(signed.hash, "pending", 0, log, signed)
        # 19: already in the mempool; 32: its sequence is used -- possibly by these bytes, in a block.
        if codespace == "sdk" and code in (19, 32):
            return self._known(signed, code, log)
        return SendResult(signed.hash, "failed", code, log, signed)

    def _known(self, signed: SignedTx, code: int, log: str) -> SendResult:
        t = self.get_transaction(signed.hash)
        if t.status == "confirmed":
            return SendResult(signed.hash, "confirmed", 0, t.log, signed)
        if t.status == "failed":
            return SendResult(signed.hash, "failed", t.code or code, t.log or log, signed)
        return SendResult(signed.hash, "pending" if code == 19 else "failed", code, log, signed)

    def get_transaction(self, tx_hash: str, denom: str = DENOM) -> TransactionInfo:
        """A transaction's status, memo and transfers of denom (default uaeth)."""
        t = self.rpc.tx(tx_hash)
        if t is None:
            return TransactionInfo(tx_hash.upper(), "pending")
        return TransactionInfo(t.hash, "confirmed" if t.code == 0 else "failed", t.height, t.code, t.codespace, t.log,
                               memo_of(t.tx), transfers(t.events, denom))

    def wait_for_transaction(self, tx_hash: str, timeout: float = 90, poll: float = 3) -> TransactionInfo:
        deadline = time.monotonic() + timeout
        while True:
            info = self.get_transaction(tx_hash)
            if info.status != "pending" or time.monotonic() >= deadline:
                return info
            time.sleep(min(poll, max(0.0, deadline - time.monotonic())))

    def incoming_payments(self, address: str, since_height: int = 1, max_results: int = 5000,
                          denom: str = DENOM) -> List[IncomingPayment]:
        """Every payment of denom (default uaeth) to address at or above since_height, oldest first (reads all pages)."""
        if not is_address(address):
            raise ValueError(f'invalid address "{address}"')  # it goes into a query string
        query = f"transfer.recipient='{address}' AND tx.height>={max(1, since_height)}"
        out, page = [], 1
        while True:
            txs, total = self.rpc.tx_search(query, page, 100)
            for t in txs:
                mine = [x for x in transfers(t.events, denom) if x.recipient == address]
                if mine:
                    amount = sum(x.amount for x in mine)
                    out.append(IncomingPayment(t.hash, t.height, t.code, mine[0].sender, amount if denom == DENOM else 0,
                                               memo_of(t.tx), amount, denom))
            if len(out) >= max_results:
                raise ValueError(f"more than {max_results} incoming transactions since height {since_height}: pass a later since_height")
            if len(txs) < 100 or page * 100 >= total:
                return out
            page += 1

    def wait_for_payment(self, address: str, memo: str, min_amount: str, since_height: int = 1,
                         timeout: float = 90, poll: float = 3) -> Optional[IncomingPayment]:
        """A confirmed payment to address with exactly memo and at least min_amount, in min_amount's
        asset, or None on timeout."""
        asset, minimum = self.assets.parse(min_amount)
        deadline = time.monotonic() + timeout
        while True:
            for p in self.incoming_payments(address, since_height, denom=asset.denom):
                if p.code == 0 and p.memo == memo and p.amount >= minimum:
                    return p
            if time.monotonic() >= deadline:
                return None
            time.sleep(min(poll, max(0.0, deadline - time.monotonic())))
