| configuration | quality proxy | Δ quality | cost/turn | latency proxy | models | max share | collapse | keep | improves |
|---|---:|---:|---:|---:|---:|---:|:---:|:---|
| baseline (all off) | 0.8494 | +0.00% | $0.000031 | 1593 ms | 2 | 0.912 | yes | reference | — |
| speed bonus only | 0.8602 | +1.27% | $0.000029 | 1147 ms | 3 | 0.510 | no | keep | quality, cost, latency, max_share |
| near-tie band only | 0.8493 | -0.01% | $0.000030 | 1552 ms | 3 | 0.873 | yes | keep | cost, latency, max_share |
| tool-error escalation only | 0.8494 | +0.00% | $0.000031 | 1593 ms | 2 | 0.912 | yes | drop | — |
| anti-collapse only | 0.8478 | -0.19% | $0.000185 | 1196 ms | 4 | 0.442 | no | keep | latency, max_share |
| all four on | 0.8562 | +0.80% | $0.000143 | 1253 ms | 4 | 0.318 | no | keep | quality, latency, max_share |
| speed weight 0.04 | 0.8602 | +1.27% | $0.000029 | 1147 ms | 3 | 0.510 | no | keep | quality, cost, latency, max_share |
| speed weight 0.08 | 0.8602 | +1.27% | $0.000029 | 1147 ms | 3 | 0.510 | no | keep | quality, cost, latency, max_share |
| speed weight 0.20 | 0.8447 | -0.55% | $0.000072 | 678 ms | 3 | 0.834 | yes | keep | latency, max_share |
| speed weight 0.30 | 0.8447 | -0.55% | $0.000072 | 678 ms | 3 | 0.834 | yes | keep | latency, max_share |
| speed easy-quality 0.00 | 0.8602 | +1.27% | $0.000029 | 1147 ms | 3 | 0.510 | no | keep | quality, cost, latency, max_share |
| speed easy-quality 0.35 | 0.8447 | -0.55% | $0.000072 | 678 ms | 3 | 0.834 | yes | keep | latency, max_share |
| speed additive weight 0.04 | 0.8602 | +1.27% | $0.000029 | 1147 ms | 3 | 0.510 | no | keep | quality, cost, latency, max_share |
| speed additive weight 0.08 | 0.8602 | +1.27% | $0.000029 | 1147 ms | 3 | 0.510 | no | keep | quality, cost, latency, max_share |
| speed additive weight 0.20 | 0.8447 | -0.55% | $0.000072 | 678 ms | 3 | 0.834 | yes | keep | latency, max_share |
| speed additive weight 0.30 | 0.8447 | -0.55% | $0.000072 | 678 ms | 3 | 0.834 | yes | keep | latency, max_share |
| speed additive only | 0.8602 | +1.27% | $0.000029 | 1147 ms | 3 | 0.510 | no | keep | quality, cost, latency, max_share |
| near-tie width 0.005 | 0.8494 | +0.00% | $0.000031 | 1593 ms | 2 | 0.912 | yes | drop | — |
| near-tie width 0.010 | 0.8494 | +0.00% | $0.000030 | 1566 ms | 3 | 0.886 | yes | keep | cost, latency, max_share |
| near-tie width 0.030 | 0.8493 | -0.01% | $0.000030 | 1552 ms | 3 | 0.873 | yes | keep | cost, latency, max_share |
| near-tie width 0.050 | 0.8492 | -0.02% | $0.000028 | 1437 ms | 3 | 0.763 | no | keep | cost, latency, max_share |
| near-tie width 0.080 | 0.8485 | -0.10% | $0.000023 | 1181 ms | 3 | 0.516 | no | keep | cost, latency, max_share |
| escalation threshold 1 | 0.8494 | +0.00% | $0.000031 | 1593 ms | 2 | 0.912 | yes | drop | — |
| escalation threshold 3 | 0.8494 | +0.00% | $0.000031 | 1593 ms | 2 | 0.912 | yes | drop | — |
| collapse cap 0.45 | 0.8476 | -0.21% | $0.000191 | 1200 ms | 4 | 0.422 | no | keep | latency, max_share |
| collapse cap 0.55 | 0.8478 | -0.19% | $0.000185 | 1196 ms | 4 | 0.442 | no | keep | latency, max_share |
| collapse cap 0.70 | 0.8478 | -0.19% | $0.000185 | 1196 ms | 4 | 0.442 | no | keep | latency, max_share |
| collapse penalty 0.25 | 0.8476 | -0.21% | $0.000097 | 1263 ms | 4 | 0.555 | no | keep | latency, max_share |
| collapse penalty 0.75 | 0.8477 | -0.19% | $0.000212 | 1169 ms | 4 | 0.396 | no | keep | latency, max_share |
| selected defaults | 0.8562 | +0.80% | $0.000143 | 1253 ms | 4 | 0.318 | no | keep | — |
