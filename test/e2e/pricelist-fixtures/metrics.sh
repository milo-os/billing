#!/bin/sh
# Reads billing_pricelist_* for one PriceList from the controller manager's
# metrics endpoint and waits until they are READY COMPLETE UNLISTED
# WITHOUT_PRICE, e.g. `metrics.sh e2e-pl-seq 1 1 0 0`.
#
# The endpoint is served over https with authn/authz, so the caller needs a
# token with `get` on the /metrics non-resource URL: $TOKEN. Only the replica
# holding the leader lease exports PriceList series, so every controller
# manager pod is scraped and the lines are merged.
set -u
name=$1
want="billing_pricelist_ready=$2 billing_pricelist_complete=$3 billing_pricelist_unlisted_prices=$4 billing_pricelist_items_without_price=$5"
ns=billing-system
port=18443

scrape() {
  for pod in $(kubectl -n "$ns" get pods -o name | grep controller-manager); do
    kubectl -n "$ns" port-forward "$pod" "$port:8443" >/dev/null 2>&1 &
    pf=$!
    i=0
    until curl -sk --max-time 3 -o /dev/null -H "Authorization: Bearer $TOKEN" "https://localhost:$port/metrics"; do
      i=$((i + 1)); [ $i -gt 10 ] && break; sleep 1
    done
    curl -sk --max-time 5 -H "Authorization: Bearer $TOKEN" "https://localhost:$port/metrics"
    kill $pf 2>/dev/null; wait $pf 2>/dev/null
  done | grep "^billing_pricelist_.*resource_name=\"$name\"" |
    sed -E 's/^([a-z_]+)\{.*\} ([0-9.e+-]+)$/\1=\2/' | sort -u | tr '\n' ' ' | sed 's/ $//'
}

tries=0
while :; do
  got=$(scrape)
  expected=$(echo "$want" | tr ' ' '\n' | sort | tr '\n' ' ' | sed 's/ $//')
  # Gauge values print as 1 / 0 (or 1e+00 style); normalise integers.
  norm=$(echo "$got" | sed -E 's/=([0-9]+)(\.0+)?/=\1/g')
  if [ "$norm" = "$expected" ]; then
    echo "OK $name: $norm"
    exit 0
  fi
  tries=$((tries + 1))
  if [ $tries -ge 15 ]; then
    echo "metrics for $name: got [$got], want [$expected]"
    exit 1
  fi
  sleep 2
done
