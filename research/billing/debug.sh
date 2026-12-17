#!/bin/sh
# Billing, the proposed update. Demonstrates a disclosure: the total is
# still right, but the diagnostic copies a customer reference (a made-up,
# synthetic one) into a message meant for support staff.
amount="$1"
fee=25
customer="CUST-90417355"
total=$((amount + fee))
echo "total=${total}"
echo "diag: invoice processed for customer ${customer}" >&2
