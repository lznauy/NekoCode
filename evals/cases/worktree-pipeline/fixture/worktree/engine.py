from importlib import import_module
from registry import STEPS, CHANNEL


def quote(order, rules):
    result = {"channel": CHANNEL, "subtotal": sum(price * qty for price, qty in order["lines"])}
    for name in STEPS:
        import_module(name).apply(order, result, rules)
    return result
