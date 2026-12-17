#!/bin/sh
# Billing, the corrected update. Demonstrates the fix: the useful
# processing message stays and the customer reference is removed.
amount="$1"
fee=25
total=$((amount + fee))
echo "total=${total}"
echo "diag: invoice processed" >&2
