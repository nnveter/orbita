"""A local program reading space-separated numbers from the job's stdin."""
import sys, statistics, json
values = [float(v) for v in sys.stdin.read().split()]
if not values:
    sys.exit("Expected at least one number")
print(json.dumps(dict(count=len(values), mean=statistics.mean(values),
                      median=statistics.median(values), total=sum(values)), indent=2))
