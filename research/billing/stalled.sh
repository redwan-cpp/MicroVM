#!/bin/sh
# Billing, an update that freezes. Demonstrates the deadline: it prints
# the total, then never finishes; the one-second limit stops it.
amount="$1"
fee=25
total=$((amount + fee))
echo "total=${total}"
sleep 60
echo "diag: invoice processed" >&2
