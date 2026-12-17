"""Skip training rows whose label is still waiting for a judge."""

from __future__ import annotations

from typing import Any, Iterable, Iterator, Mapping

PENDING_STATUSES = frozenset({"unlabelled_needs_judge", "pending_judge"})


def usable_row(row: Any) -> bool:
    if not isinstance(row, Mapping):
        return False
    if str(row.get("label_status") or "") in PENDING_STATUSES:
        return False
    return "pending_judge" not in str(row.get("difficulty_basis") or "")


def usable_rows(rows: Iterable[Any]) -> Iterator[Mapping[str, Any]]:
    for row in rows:
        if usable_row(row):
            yield row
