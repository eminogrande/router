# Offline tool-output compression benchmark — results

Tokenizer: `tiktoken 0.14.0 o200k_base` · timeout 30.0 s · platform `linux`

Versions: {"9router_commit": "e6214d74f5830fb8f2301cdf449d471031f0e154", "headroom_pin": "0.46.0", "node": "v22.24.0", "python": "3.13.5", "rtk": "rtk 1.4.0"}

Tokens are `tiktoken o200k_base` counts of the tool-result text only.
A fallback keeps the unmodified original (see the `fallback` column).
A blocked dependency has no numbers and is excluded from the totals.
`elapsed ms` is subprocess wall time for every mode; Headroom's internal `compress_ms` is recorded separately in results.json (`headroom_reported`).

| fixture | mode | tokens before | tokens after | reduction | elapsed ms | fallback | markers lost |
| --- | --- | --- | --- | --- | --- | --- | --- |
| success_log_repeated | rtk-log | 7999 | 34 | 99.6% | 9.6 | - | marker_mid_4d1e, marker_end_9f3a |
| success_log_repeated | rtk-err | 7999 | 10 | 99.9% | 8.48 | - | marker_mid_4d1e, marker_end_9f3a |
| success_log_repeated | rtk-read-minimal | 7999 | 7998 | 0.0% | 6.65 | - | - |
| success_log_repeated | rtk-json | 7999 | 7999 | 0.0% | 2.44 | unsupported-input: rtk: Failed to parse JSON: expected value at line 1 column 1 | - |
| success_log_repeated | headroom | 7999 | 39 | 99.5% | 681.53 | - | marker_mid_4d1e, marker_end_9f3a |
| success_log_repeated | 9router-rtk-port | 7999 | 7999 | 0.0% | 52.01 | - | - |
| failing_log_errors_mid_and_end | rtk-log | 8010 | 90 | 98.9% | 7.88 | - | - |
| failing_log_errors_mid_and_end | rtk-err | 8010 | 28 | 99.7% | 7.99 | - | marker_end_9f3a |
| failing_log_errors_mid_and_end | rtk-read-minimal | 8010 | 8009 | 0.0% | 5.47 | - | - |
| failing_log_errors_mid_and_end | rtk-json | 8010 | 8010 | 0.0% | 2.11 | unsupported-input: rtk: Failed to parse JSON: expected value at line 1 column 1 | - |
| failing_log_errors_mid_and_end | headroom | 8010 | 305 | 96.2% | 666.48 | - | - |
| failing_log_errors_mid_and_end | 9router-rtk-port | 8010 | 8010 | 0.0% | 56.8 | - | - |
| grep_paths_and_line_numbers | rtk-log | 5108 | 98 | 98.1% | 7.98 | - | src/pkg6/file150.go:250:, Err_marker_grep_mid_7c01 |
| grep_paths_and_line_numbers | rtk-err | 5108 | 5108 | 0.0% | 7.83 | - | - |
| grep_paths_and_line_numbers | rtk-read-minimal | 5108 | 5108 | 0.0% | 5.33 | - | - |
| grep_paths_and_line_numbers | rtk-json | 5108 | 5108 | 0.0% | 2.14 | unsupported-input: rtk: Failed to parse JSON: expected value at line 1 column 1 | - |
| grep_paths_and_line_numbers | headroom | 5108 | 282 | 94.5% | 680.74 | - | src/pkg6/file150.go:250:, Err_marker_grep_mid_7c01 |
| grep_paths_and_line_numbers | 9router-rtk-port | 5108 | 5108 | 0.0% | 54.93 | - | - |
| pytest_two_failures | rtk-log | 976 | 91 | 90.7% | 7.34 | - | test_marker_pytest_mid_5e2f, test_marker_pytest_end_a1b0, assert 41 == 42, 2 failed, 60 passed |
| pytest_two_failures | rtk-err | 976 | 61 | 93.8% | 7.61 | - | tests/test_case_061.py:12, assert 41 == 42 |
| pytest_two_failures | rtk-read-minimal | 976 | 975 | 0.1% | 5.24 | - | - |
| pytest_two_failures | rtk-json | 976 | 976 | 0.0% | 2.17 | unsupported-input: rtk: Failed to parse JSON: expected value at line 1 column 1 | - |
| pytest_two_failures | headroom | 976 | 976 | 0.0% | 588.77 | - | - |
| pytest_two_failures | 9router-rtk-port | 976 | 84 | 91.4% | 50.55 | - | test_marker_pytest_end_a1b0 |
| exact_json_large_array | rtk-log | 14709 | 14709 | 0.0% | 8.22 | json-invalid | - |
| exact_json_large_array | rtk-err | 14709 | 14709 | 0.0% | 8.44 | json-invalid | - |
| exact_json_large_array | rtk-read-minimal | 14709 | 14709 | 0.0% | 5.47 | json-changed | - |
| exact_json_large_array | rtk-json | 14709 | 14709 | 0.0% | 15.04 | json-invalid | - |
| exact_json_large_array | headroom | 14709 | 14709 | 0.0% | 768.1 | json-invalid | - |
| exact_json_large_array | 9router-rtk-port | 14709 | 14709 | 0.0% | 51.92 | - | - |
| exact_json_tool_calls | rtk-log | 167 | 167 | 0.0% | 6.87 | json-invalid | - |
| exact_json_tool_calls | rtk-err | 167 | 167 | 0.0% | 7.25 | json-invalid | - |
| exact_json_tool_calls | rtk-read-minimal | 167 | 167 | 0.0% | 5.24 | json-changed | - |
| exact_json_tool_calls | rtk-json | 167 | 167 | 0.0% | 5.06 | json-invalid | - |
| exact_json_tool_calls | headroom | 167 | 167 | 0.0% | 591.98 | - | - |
| exact_json_tool_calls | 9router-rtk-port | 167 | 167 | 0.0% | 68.29 | - | - |
| code_with_compile_error | rtk-log | 1235 | 108 | 91.3% | 6.91 | - | - |
| code_with_compile_error | rtk-err | 1235 | 35 | 97.2% | 7.06 | - | - |
| code_with_compile_error | rtk-read-minimal | 1235 | 1234 | 0.1% | 5.52 | - | - |
| code_with_compile_error | rtk-json | 1235 | 1235 | 0.0% | 1.99 | unsupported-input: rtk: Failed to parse JSON: expected ident at line 1 column 2 | - |
| code_with_compile_error | headroom | 1235 | 1235 | 0.0% | 583.37 | - | - |
| code_with_compile_error | 9router-rtk-port | 1235 | 1235 | 0.0% | 53.17 | - | - |
| repeated_block_with_last_warning | rtk-log | 1516 | 81 | 94.7% | 7.26 | - | - |
| repeated_block_with_last_warning | rtk-err | 1516 | 16 | 98.9% | 7.52 | - | user:profile:0001 |
| repeated_block_with_last_warning | rtk-read-minimal | 1516 | 1515 | 0.1% | 5.34 | - | - |
| repeated_block_with_last_warning | rtk-json | 1516 | 1516 | 0.0% | 1.95 | unsupported-input: rtk: Failed to parse JSON: expected value at line 1 column 1 | - |
| repeated_block_with_last_warning | headroom | 1516 | 62 | 95.9% | 614.98 | - | - |
| repeated_block_with_last_warning | 9router-rtk-port | 1516 | 60 | 96.0% | 54.16 | - | - |
| small_output | rtk-log | 2 | 2 | 0.0% | 6.74 | expansion | - |
| small_output | rtk-err | 2 | 2 | 0.0% | 7.06 | expansion | - |
| small_output | rtk-read-minimal | 2 | 1 | 50.0% | 5.05 | - | - |
| small_output | rtk-json | 2 | 2 | 0.0% | 1.96 | unsupported-input: rtk: Failed to parse JSON: expected value at line 1 column 1 | - |
| small_output | headroom | 2 | 2 | 0.0% | 569.18 | - | - |
| small_output | 9router-rtk-port | 2 | 2 | 0.0% | 50.1 | - | - |

## Aggregate (sum over all fixtures, after fallback; blocked modes excluded)

| mode | status | tokens before | tokens after | reduction | fixtures with marker loss | fallbacks |
| --- | --- | --- | --- | --- | --- | --- |
| rtk-log | ok | 39722 | 15380 | 61.3% | 3/9 | 3/9 |
| rtk-err | ok | 39722 | 20136 | 49.3% | 4/9 | 3/9 |
| rtk-read-minimal | ok | 39722 | 39716 | 0.0% | 0/9 | 2/9 |
| rtk-json | ok | 39722 | 39722 | 0.0% | 0/9 | 9/9 |
| headroom | ok | 39722 | 17777 | 55.2% | 2/9 | 1/9 |
| 9router-rtk-port | ok | 39722 | 37374 | 5.9% | 1/9 | 0/9 |
