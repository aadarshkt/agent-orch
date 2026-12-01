"""Tiny shopping cart used as the Agent Orchestrator demo target.

Planted bug (issue #1): the SAVE10 coupon is applied once per line item
instead of once per cart, so a 3-item cart gets roughly 30% off.
"""
from dataclasses import dataclass, field

TAX_RATE = 0.18
COUPONS = {"SAVE10": 0.10}


@dataclass
class Item:
    name: str
    price: float
    qty: int = 1


@dataclass
class Cart:
    items: list = field(default_factory=list)
    coupon: str | None = None

    def add(self, name: str, price: float, qty: int = 1) -> None:
        if price < 0 or qty < 1:
            raise ValueError("price must be >= 0 and qty >= 1")
        self.items.append(Item(name, price, qty))

    def subtotal(self) -> float:
        return sum(i.price * i.qty for i in self.items)

    def discount(self) -> float:
        rate = COUPONS.get(self.coupon or "", 0.0)
        total = 0.0
        for _ in self.items:
            total += self.subtotal() * rate  # BUG: should be applied once
        return total

    def total(self) -> float:
        taxable = self.subtotal() - self.discount()
        return round(taxable * (1 + TAX_RATE), 2)
