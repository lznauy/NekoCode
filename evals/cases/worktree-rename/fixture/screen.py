from timer import format_elapsed

PREFIX = "Elapsed · "


def line(seconds):
    return PREFIX + format_elapsed(seconds)
