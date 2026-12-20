"""What a transaction pays for gas. Every Aether node asks a minimum price per gas
(minimum-gas-prices; on aether-1 0.0001uaeth, or 0.0005 in the USDC voucher) and refuses a fee
under it; paying more is a tip, which goes first when blocks are full. Same rule as the Go
wallet's FeeFor (shared vectors: clients/testdata/fees.json)."""

import re
from decimal import ROUND_CEILING, Decimal
from typing import List, Optional, Tuple

GasPrice = Tuple[Decimal, str]  # (amount per gas, denom)

_PRICE = re.compile(r"^([0-9]+(?:\.[0-9]+)?)([a-zA-Z][a-zA-Z0-9/:._-]{2,127})$")


def parse_gas_prices(s: str) -> List[GasPrice]:
    """Parses a price list as nodes print it: "0.000100000000000000uaeth,0.0005ibc/..."."""
    out: List[GasPrice] = []
    for part in s.split(","):
        p = part.strip()
        if not p:
            continue
        m = _PRICE.match(p)
        if not m:
            raise ValueError(f'price "{p}" isn\'t an amount followed by a denom')
        out.append((Decimal(m.group(1)), m.group(2)))
    return out


def fee_for(prices: List[GasPrice], denom: str, gas: int, tip: float = 1) -> Optional[Tuple[int, str]]:
    """The fee (amount, denom) a transaction asking gas pays at prices, times tip (at least 1): in
    denom if prices name it, else in uaeth, else in the first denom priced; rounded up. None when
    nothing is priced (no fee)."""
    if not tip >= 1:
        raise ValueError(f"tip {tip}: at least 1")
    positive = [p for p in prices if p[0] > 0]
    price = next((p for p in positive if p[1] == denom), None) or next((p for p in positive if p[1] == "uaeth"), None) \
        or (positive[0] if positive else None)
    if price is None:
        return None
    amount = (price[0] * gas * Decimal(str(tip))).to_integral_value(rounding=ROUND_CEILING)
    return int(amount), price[1]


MAX_AUTO_GAS_PRICE = "0.001"
"""The most this wallet pays per gas when it takes the price from the node (gas_price "auto"): 0.001
base units, any denom; 10x aether-1's uaeth minimum and 2x its USDC one. A node that asks more may
be misconfigured or hostile, so the wallet refuses rather than pay it. A price you give yourself and
the tip aren't capped. Same as the Go wallet's MaxAutoGasPrice (clients/testdata/fees.json)."""

GAS_PRICE_ABOVE_CEILING = "GAS_PRICE_ABOVE_CEILING"
"""The code a refused automatic price's error starts with."""


class GasPriceAboveCeilingError(ValueError):
    """The node's price was above MAX_AUTO_GAS_PRICE."""

    code = GAS_PRICE_ABOVE_CEILING

    def __init__(self, price: GasPrice):
        self.price = price
        super().__init__(
            f"{GAS_PRICE_ABOVE_CEILING}: the node asks {price[0]}{price[1]} per gas, above this wallet's "
            f"ceiling of {MAX_AUTO_GAS_PRICE} for an automatic price; it may be misconfigured or hostile, "
            "so use another node, or give the price yourself (gas_price) to pay it anyway")


def auto_fee_for(prices: List[GasPrice], denom: str, gas: int, tip: float = 1) -> Optional[Tuple[int, str]]:
    """fee_for for prices the node gave (gas_price "auto"): raises GasPriceAboveCeilingError when the
    price it would pay is above MAX_AUTO_GAS_PRICE. Only the price actually paid is checked."""
    positive = [p for p in prices if p[0] > 0]
    price = next((p for p in positive if p[1] == denom), None) or next((p for p in positive if p[1] == "uaeth"), None) \
        or (positive[0] if positive else None)
    if price is not None and price[0] > Decimal(MAX_AUTO_GAS_PRICE):
        raise GasPriceAboveCeilingError(price)
    return fee_for(prices, denom, gas, tip)
