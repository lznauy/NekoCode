def mask_email(address):
    return '***@' + address.rsplit('@', 1)[1]
