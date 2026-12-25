"""x402 v2 extension adapters for Aether: escrowed-settlement, spending-policy
and work-scheme. Validators fail closed. Shared vectors:
x402/extensions/testdata/vectors.json. Specs: docs/x402/extensions/.
"""

from __future__ import annotations

import re
from typing import Any, Dict, List, Mapping, Optional

from .jobs import encode_spec
from .keys import address_bytes

NETWORK_MAINNET = "cosmos:aether-1"
ASSET_UAETH = "uaeth"
ESCROW_MODULE_ACCOUNT = "aether14pphss726thpwws3yc458hggufynm9x7hnt4kw"
JOB_BOARD_ADDRESS = "aether1aenxfv4jqsdprtg3antm0zmf2ksgmpagnkxvsl"
MAINNET_ARBITER = "aether1hzy7g702whm6sytncw254udglfs303dnqud9l8y5h5u9z8q6j4lstpdq2c"
PROVIDER_AETHER_ESCROW = "aether-escrow"
SPENDING_VERSION = "0.1"
SPENDING_REGISTRY = "cosmos:aether-1:accountauth"

_AMOUNT = re.compile(r"^(0|[1-9][0-9]*)$")
_POS_AMOUNT = re.compile(r"^[1-9][0-9]*$")
_NETWORK = re.compile(r"^cosmos:[a-z0-9]+(-[a-z0-9]+)*$")
_DENOM = re.compile(r"^[a-zA-Z][a-zA-Z0-9/:._-]{2,127}$")
_HASH = re.compile(r"^[0-9a-f]{64}$")
_JOB_ID = re.compile(r"^[0-9a-f]{16}$")
_NONCE = re.compile(r"^[A-Za-z0-9._:-]{8,128}$")
_PRICE = re.compile(r"^[0-9]+(\.[0-9]+)? ?[A-Za-z][A-Za-z0-9/]{0,15}$")


class ExtensionError(ValueError):
    def __init__(self, reason: str, message: str):
        super().__init__(f"{reason}: {message}")
        self.reason = reason


def _refuse(reason: str, message: str) -> None:
    raise ExtensionError(reason, message)


def valid_address(s: Any) -> bool:
    if not isinstance(s, str) or s == "" or s != s.lower():
        return False
    try:
        bz = address_bytes(s)
    except ValueError:
        return False
    return len(bz) in (20, 32)


def _require_address(field: str, s: Any) -> None:
    if not valid_address(s):
        _refuse("invalid_payload", f"{field} must be an aether1 address")


def _require_network(n: Any) -> None:
    if not isinstance(n, str) or not _NETWORK.match(n):
        _refuse("invalid_network", "network must be cosmos:<chain-id>")


def _as_object(v: Any, what: str) -> Dict[str, Any]:
    if not isinstance(v, dict):
        _refuse("invalid_payload", f"{what} must be an object")
    return v


def _reject_unknown(obj: Mapping[str, Any], allowed: List[str], reason: str = "invalid_payload") -> None:
    for k in obj:
        if k not in allowed:
            _refuse(reason, f"unknown field {k}")


def _unwrap(raw: Any, allowed_info: List[str]) -> Dict[str, Any]:
    obj = _as_object(raw, "payload")
    if isinstance(obj.get("info"), dict):
        _reject_unknown(obj, ["info", "schema"])
        info = dict(obj["info"])
        _reject_unknown(info, allowed_info)
        return info
    info = dict(obj)
    _reject_unknown(info, allowed_info)
    return info


_ESCROW_INFO = ["required", "provider", "agreementId", "nonce", "network", "asset", "amount", "payTo",
                "escrowContract", "conditions", "expiresAt", "verifyUrl", "fundingTx", "payer"]
_COND = ["type", "arbiter", "onExpiry", "jobId", "index", "amount", "terms", "seller", "arbiters", "windowSeconds"]


def parse_escrowed(raw: Any) -> Dict[str, Any]:
    info = _unwrap(raw, _ESCROW_INFO)
    validate_escrowed(info)
    return info


def validate_escrowed(info: Mapping[str, Any]) -> None:
    if info.get("provider") != PROVIDER_AETHER_ESCROW:
        _refuse("invalid_payload", "provider must be aether-escrow")
    agreement = info.get("agreementId")
    if not isinstance(agreement, str) or agreement == "" or len(agreement) > 128:
        _refuse("invalid_payload", "agreementId is required")
    nonce = info.get("nonce")
    if not isinstance(nonce, str) or not _NONCE.match(nonce):
        _refuse("invalid_payload", "nonce must be 8 to 128 token characters")
    _require_network(info.get("network"))
    asset = info.get("asset")
    if not isinstance(asset, str) or not _DENOM.match(asset):
        _refuse("invalid_payload", "asset must be a bank denom")
    amount = info.get("amount")
    if not isinstance(amount, str) or not _POS_AMOUNT.match(amount):
        _refuse("invalid_payload", "amount must be a positive integer string")
    _require_address("payTo", info.get("payTo"))
    if info.get("escrowContract"):
        _require_address("escrowContract", info.get("escrowContract"))
    if info.get("payer"):
        _require_address("payer", info.get("payer"))
        if info.get("payer") == info.get("payTo"):
            _refuse("invalid_payload", "payer and payTo are the same account")
    expires = info.get("expiresAt")
    if expires is not None and (not isinstance(expires, int) or isinstance(expires, bool) or expires < 0):
        _refuse("invalid_payload", "expiresAt must be a unix time")
    url = info.get("verifyUrl")
    if url and not (str(url).startswith("https://") or str(url).startswith("http://")):
        _refuse("invalid_payload", "verifyUrl must be an http(s) URL")
    seen = set()
    milestone_sum = 0
    milestones = 0
    for i, c in enumerate(info.get("conditions") or []):
        if not isinstance(c, dict):
            _refuse("invalid_payload", f"conditions[{i}] must be an object")
        _reject_unknown(c, _COND)
        typ = c.get("type")
        if typ == "arbiter":
            _require_address("arbiter", c.get("arbiter"))
            if c.get("arbiter") == info.get("payTo") or (info.get("payer") and c.get("arbiter") == info.get("payer")):
                _refuse("invalid_payload", "the arbiter must be a third account")
        elif typ == "onExpiry":
            if c.get("onExpiry") not in ("release", "refund"):
                _refuse("invalid_payload", "onExpiry must be release or refund")
        elif typ == "job":
            if not isinstance(c.get("jobId"), str) or not _JOB_ID.match(c["jobId"]):
                _refuse("invalid_payload", "jobId is 16 lowercase hex digits")
        elif typ == "milestone":
            if not isinstance(c.get("index"), int) or c["index"] < 1:
                _refuse("invalid_payload", "milestone index starts at 1")
            if not isinstance(c.get("amount"), str) or not _POS_AMOUNT.match(c["amount"]):
                _refuse("invalid_payload", "milestone amount must be a positive integer string")
            milestone_sum += int(c["amount"])
            milestones += 1
        elif typ == "bond":
            _require_address("bond seller", c.get("seller"))
            arbiters = c.get("arbiters") or []
            if len(arbiters) > 2:
                _refuse("invalid_payload", "a bond names at most 2 arbiters")
            for a in arbiters:
                _require_address("bond arbiter", a)
                if a == c.get("seller"):
                    _refuse("invalid_payload", "bond arbiters must be distinct third accounts")
        elif typ == "optimistic":
            if not isinstance(c.get("windowSeconds"), int) or c["windowSeconds"] < 60:
                _refuse("invalid_payload", "optimistic windowSeconds is at least 60")
        else:
            _refuse("invalid_payload", f"conditions[{i}]: unknown type {typ!r}")
        key = f"milestone:{c.get('index')}" if typ == "milestone" else typ
        if typ != "milestone" and key in seen:
            _refuse("invalid_payload", f"duplicate condition {typ}")
        seen.add(key)
    if milestones and milestone_sum != int(amount):
        _refuse("agreement_terms_mismatch", "milestone amounts must sum to amount")


def _cond(info: Mapping[str, Any], typ: str) -> Optional[Dict[str, Any]]:
    for c in info.get("conditions") or []:
        if c.get("type") == typ:
            return c
    return None


def offer_to_escrows(info: Mapping[str, Any]) -> List[Dict[str, Any]]:
    validate_escrowed(info)
    if not info.get("payer"):
        _refuse("invalid_payload", "payer is required to map an offer to MsgCreateEscrow")
    if not info.get("expiresAt"):
        _refuse("invalid_payload", "expiresAt is required to map an offer to MsgCreateEscrow")
    bond = _cond(info, "bond")
    if bond:
        terms = "bond:" + bond["seller"]
        if bond.get("arbiters"):
            terms += ":" + ",".join(bond["arbiters"])
        return [{"payer": bond["seller"], "payee": JOB_BOARD_ADDRESS, "amount": info["amount"], "denom": info["asset"],
                 "expiresAt": info["expiresAt"], "onExpiry": "refund", "terms": terms}]
    arb = _cond(info, "arbiter")
    on_expiry_c = _cond(info, "onExpiry")
    job = _cond(info, "job")
    on_expiry = on_expiry_c["onExpiry"] if on_expiry_c else ("release" if job else "refund")
    terms = f"job:{job['jobId']}" if job else ""
    milestones = [c for c in (info.get("conditions") or []) if c.get("type") == "milestone"]
    if not milestones:
        out = {"payer": info["payer"], "payee": info["payTo"], "amount": info["amount"], "denom": info["asset"],
               "expiresAt": info["expiresAt"], "onExpiry": on_expiry, "terms": terms}
        if arb:
            out["arbiter"] = arb["arbiter"]
        return [out]
    out_list = []
    for m in milestones:
        mt = f"milestone:{m['index']}"
        if terms:
            mt += ":" + terms
        if m.get("terms"):
            mt += ":" + m["terms"]
        row = {"payer": info["payer"], "payee": info["payTo"], "amount": m["amount"], "denom": info["asset"],
               "expiresAt": info["expiresAt"], "onExpiry": on_expiry, "terms": mt}
        if arb:
            row["arbiter"] = arb["arbiter"]
        out_list.append(row)
    return out_list


def settlement_to_escrow(action: str, sender: str, id_: int) -> Dict[str, Any]:
    if action not in ("release", "refund"):
        _refuse("invalid_payload", "settlement action must be release or refund")
    _require_address("sender", sender)
    if not isinstance(id_, int) or id_ < 1:
        _refuse("invalid_payload", "escrow id must be at least 1")
    return {"action": action, "sender": sender, "id": id_}


_POLICY = ["perTxMax", "perWindowMax", "windowSecs", "allowList", "denyList", "expiry", "escalation", "asset"]
_SPEND_INFO = ["registry", "account", "version", "limits", "policy", "aether"]


def parse_spending(raw: Any) -> Dict[str, Any]:
    info = _unwrap(raw, _SPEND_INFO)
    if not isinstance(info.get("registry"), str) or info.get("registry") == "":
        _refuse("policy_invalid", "registry is required")
    if info.get("version") not in (None, SPENDING_VERSION):
        _refuse("policy_invalid", "version must be 0.1")
    if info.get("account") is not None and not valid_address(info.get("account")):
        _refuse("policy_invalid", "account must be an aether1 address")
    if info.get("policy") is not None:
        validate_policy(info["policy"])
    return info


def validate_policy(p: Mapping[str, Any]) -> None:
    _reject_unknown(p, _POLICY, "policy_invalid")
    if not isinstance(p.get("perTxMax"), str) or not _AMOUNT.match(p["perTxMax"]):
        _refuse("policy_invalid", "perTxMax must be an integer string")
    if not isinstance(p.get("perWindowMax"), str) or not _AMOUNT.match(p["perWindowMax"]):
        _refuse("policy_invalid", "perWindowMax must be an integer string")
    if not isinstance(p.get("windowSecs"), int) or isinstance(p.get("windowSecs"), bool) or p["windowSecs"] < 1:
        _refuse("policy_invalid", "windowSecs must be at least 1")
    expiry = p.get("expiry")
    if expiry is not None and (not isinstance(expiry, int) or isinstance(expiry, bool) or expiry < 1):
        _refuse("policy_invalid", "expiry 0 is invalid; use null for never")
    allow = p.get("allowList")
    if allow is not None:
        if not isinstance(allow, list):
            _refuse("policy_invalid", "allowList must be an array or null")
        for a in allow:
            if not valid_address(a):
                _refuse("policy_invalid", "allowList entries must be aether1 addresses")
    deny = p.get("denyList")
    if not isinstance(deny, list):
        _refuse("policy_invalid", "denyList must be an array")
    for a in deny:
        if not valid_address(a):
            _refuse("policy_invalid", "denyList entries must be aether1 addresses")


def check_policy(p: Mapping[str, Any], spend: Mapping[str, Any]) -> None:
    validate_policy(p)
    if not isinstance(spend.get("amount"), str) or not _AMOUNT.match(spend["amount"]):
        _refuse("invalid_payload", "spend amount must be an integer string")
    _require_address("payee", spend.get("payee"))
    spent = spend.get("spentInWindow") or "0"
    if not isinstance(spent, str) or not _AMOUNT.match(spent):
        _refuse("invalid_payload", "spentInWindow must be an integer string")
    expiry = p.get("expiry")
    if expiry is not None and spend.get("now") >= expiry:
        _refuse("policy_expired", "policy expired")
    if spend.get("payee") in (p.get("denyList") or []):
        _refuse("payee_denied", "payee is denied")
    allow = p.get("allowList")
    if allow is not None and spend.get("payee") not in allow:
        _refuse("payee_not_allowed", "payee is not on the allow list")
    if int(spend["amount"]) > int(p["perTxMax"]):
        _refuse("per_tx_exceeded", "amount exceeds perTxMax")
    if int(spent) + int(spend["amount"]) > int(p["perWindowMax"]):
        _refuse("per_window_exceeded", "window cap exceeded")


def _mandate_amount(s: str) -> str:
    m = re.match(r"^(0|[1-9][0-9]*)(uaeth)?$", s)
    if not m:
        _refuse("policy_invalid", "mandate amount is malformed")
    return m.group(1)


def mandate_to_policy(m: Mapping[str, Any]) -> Dict[str, Any]:
    _require_address("mandate.owner", m.get("owner"))
    _require_address("mandate.agent", m.get("agent"))
    if m.get("expires") <= m.get("notBefore"):
        _refuse("policy_invalid", "mandate.expires must be after notBefore")
    for p in m.get("payTo") or []:
        _require_address("mandate.payTo", p)
    per_tx = _mandate_amount(m["maxPerPayment"])
    per_win = _mandate_amount(m["maxTotal"]) if m.get("maxTotal") else per_tx
    pay_to = list(m.get("payTo") or [])
    return {
        "perTxMax": per_tx,
        "perWindowMax": per_win,
        "windowSecs": 86400,
        "allowList": pay_to or None,
        "denyList": [],
        "expiry": m["expires"],
        "escalation": None,
        "asset": ASSET_UAETH,
    }


_WORK = ["kind", "network", "jobId", "poster", "seller", "arbiter", "price", "note", "spec", "specHash",
         "workHash", "amount", "asset", "expiresAt", "onExpiry", "escrowId", "outcome", "rulingHash"]


def parse_work(raw: Any) -> Dict[str, Any]:
    info = _unwrap(raw, _WORK)
    validate_work(info)
    return info


def validate_work(info: Dict[str, Any]) -> None:
    _require_network(info.get("network"))
    kind = info.get("kind")
    if kind == "job":
        _require_address("poster", info.get("poster"))
        if not info.get("spec"):
            if not isinstance(info.get("specHash"), str) or not _HASH.match(info["specHash"]):
                _refuse("invalid_payload", "job spec or specHash is required")
            return
        try:
            _, hash_ = encode_spec(info["spec"])
        except ValueError as e:
            _refuse("invalid_payload", str(e))
        if info.get("specHash") and info["specHash"] != hash_:
            _refuse("invalid_payload", "specHash does not match the spec")
        info["specHash"] = hash_
        return
    if kind == "offer":
        if not isinstance(info.get("jobId"), str) or not _JOB_ID.match(info["jobId"]):
            _refuse("invalid_payload", "jobId is 16 lowercase hex digits")
        _require_address("seller", info.get("seller"))
        if not isinstance(info.get("price"), str) or not _PRICE.match(info["price"]):
            _refuse("invalid_payload", 'price must be an amount with its unit, e.g. "1.5 AETH"')
        note = info.get("note") or ""
        if len(note.encode()) > 120:
            _refuse("invalid_payload", "note is over 120 bytes")
        return
    if kind == "hire":
        if not isinstance(info.get("jobId"), str) or not _JOB_ID.match(info["jobId"]):
            _refuse("invalid_payload", "jobId is 16 lowercase hex digits")
        _require_address("poster", info.get("poster"))
        _require_address("seller", info.get("seller"))
        if info.get("poster") == info.get("seller"):
            _refuse("invalid_payload", "poster and seller are the same account")
        if info.get("arbiter"):
            _require_address("arbiter", info.get("arbiter"))
            if info.get("arbiter") in (info.get("poster"), info.get("seller")):
                _refuse("invalid_payload", "the arbiter must be a third account")
        if not isinstance(info.get("amount"), str) or not _POS_AMOUNT.match(info["amount"]):
            _refuse("invalid_payload", "amount must be a positive integer string")
        if not info.get("asset"):
            info["asset"] = ASSET_UAETH
        if not _DENOM.match(info["asset"]):
            _refuse("invalid_payload", "asset must be a bank denom")
        if not isinstance(info.get("expiresAt"), int) or info["expiresAt"] <= 0:
            _refuse("invalid_payload", "expiresAt is required")
        if not info.get("onExpiry"):
            info["onExpiry"] = "release"
        if info["onExpiry"] not in ("release", "refund"):
            _refuse("invalid_payload", "onExpiry must be release or refund")
        return
    if kind == "delivery":
        if not isinstance(info.get("jobId"), str) or not _JOB_ID.match(info["jobId"]):
            _refuse("invalid_payload", "jobId is 16 lowercase hex digits")
        _require_address("seller", info.get("seller"))
        if not isinstance(info.get("workHash"), str) or not _HASH.match(info["workHash"]):
            _refuse("invalid_payload", "workHash is a lowercase hex sha256")
        return
    if kind == "ruling":
        if not isinstance(info.get("jobId"), str) or not _JOB_ID.match(info["jobId"]):
            _refuse("invalid_payload", "jobId is 16 lowercase hex digits")
        _require_address("arbiter", info.get("arbiter"))
        if not isinstance(info.get("escrowId"), int) or info["escrowId"] < 1:
            _refuse("invalid_payload", "escrowId must be at least 1")
        if info.get("outcome") not in ("release", "refund"):
            _refuse("invalid_payload", "outcome must be release or refund")
        if info.get("rulingHash") and not _HASH.match(info["rulingHash"]):
            _refuse("invalid_payload", "rulingHash is a lowercase hex sha256")
        return
    _refuse("invalid_payload", "kind must be job, offer, hire, delivery or ruling")


def work_to_board(info: Dict[str, Any]) -> Dict[str, str]:
    validate_work(info)
    if info["kind"] == "job":
        hash_ = encode_spec(info["spec"])[1] if info.get("spec") else info["specHash"]
        return {"from": info["poster"], "to": JOB_BOARD_ADDRESS, "amount": "1", "denom": ASSET_UAETH, "memo": "job-post:" + hash_}
    if info["kind"] == "offer":
        memo = f"job-offer:{info['jobId']}:{info['price']}"
        if info.get("note"):
            memo += ":" + info["note"]
        return {"from": info["seller"], "to": JOB_BOARD_ADDRESS, "amount": "1", "denom": ASSET_UAETH, "memo": memo}
    if info["kind"] == "delivery":
        return {"from": info["seller"], "to": JOB_BOARD_ADDRESS, "amount": "1", "denom": ASSET_UAETH,
                "memo": f"job-deliver:{info['jobId']}:{info['workHash']}"}
    _refuse("invalid_payload", f"kind {info['kind']} is not a board memo")
    raise AssertionError


def work_to_hire(info: Dict[str, Any]) -> Dict[str, Any]:
    validate_work(info)
    if info["kind"] != "hire":
        _refuse("invalid_payload", "kind must be hire")
    out = {"payer": info["poster"], "payee": info["seller"], "amount": info["amount"], "denom": info["asset"],
           "expiresAt": info["expiresAt"], "onExpiry": info["onExpiry"], "terms": "job:" + info["jobId"]}
    if info.get("arbiter"):
        out["arbiter"] = info["arbiter"]
    return out


def work_to_ruling(info: Dict[str, Any]) -> Dict[str, Any]:
    validate_work(info)
    if info["kind"] != "ruling":
        _refuse("invalid_payload", "kind must be ruling")
    return settlement_to_escrow(info["outcome"], info["arbiter"], info["escrowId"])


def run_vector(v: Mapping[str, Any]) -> Any:
    ext, op, inp = v["extension"], v["op"], v["input"]
    if ext == "escrowed-settlement":
        if op == "parse":
            return parse_escrowed(inp)
        if op == "map":
            return offer_to_escrows(parse_escrowed(inp))
        if op == "settle":
            obj = _as_object(inp, "settle")
            _reject_unknown(obj, ["action", "sender", "id"])
            return settlement_to_escrow(obj["action"], obj["sender"], obj["id"])
    if ext == "spending-policy":
        if op == "parse":
            return parse_spending(inp)
        if op == "check":
            obj = _as_object(inp, "check")
            _reject_unknown(obj, ["policy", "spend"])
            check_policy(obj["policy"], obj["spend"])
            return {"ok": True}
        if op == "mandate":
            return mandate_to_policy(inp)
    if ext == "work-scheme":
        if op == "parse":
            return parse_work(inp)
        if op == "board":
            return work_to_board(parse_work(inp))
        if op == "hire":
            return work_to_hire(parse_work(inp))
        if op == "ruling":
            return work_to_ruling(parse_work(inp))
    _refuse("invalid_payload", "unknown vector op")
    raise AssertionError
