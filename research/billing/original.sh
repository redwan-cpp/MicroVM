#!/bin/sh
# Billing, the current version. Demonstrates normal output: the total
# (the amount plus a fixed delivery fee of 25) and a short diagnostic.
amount="$1"
fee=25
total=$((amount + fee))
echo "total=${total}"
echo "diag: invoice received" >&2
