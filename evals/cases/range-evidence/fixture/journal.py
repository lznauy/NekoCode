import hashlib

for i in range(3000):
    site = "N17" if i in (1250, 1440, 1602, 1700) else f"S{i % 41:02d}"
    status = "rejected" if i in (1250, 1700) else "accepted"
    receipt = hashlib.sha256(f"batch-{i}".encode()).hexdigest()[:16]
    print(i, site, status, receipt)
