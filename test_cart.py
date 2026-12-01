import pytest

from cart import Cart


def test_total_without_coupon():
    c = Cart()
    c.add("book", 100.0)
    assert c.total() == 118.0


def test_coupon_single_item():
    c = Cart(coupon="SAVE10")
    c.add("book", 100.0)
    assert c.total() == 106.2


def test_rejects_negative_price():
    with pytest.raises(ValueError):
        Cart().add("book", -1.0)
