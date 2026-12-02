"""Cost of a model call. Milestone 5."""
from decimal import Decimal


def cost_usd(provider: str, model: str, input_tokens: int, output_tokens: int,
             cached_input_tokens: int = 0) -> Decimal:
    """USD for one call from a per-model price table (USD per million tokens).

    Keep the table in a YAML file under config/ so prices can change without a
    deploy. Unknown model: return 0 and let the caller flag the record, don't
    raise; an unpriced model must not break a running trial.
    """
    raise NotImplementedError("TODO(you): BUILD_GUIDE milestone 5")
