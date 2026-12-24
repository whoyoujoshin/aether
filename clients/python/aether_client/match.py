"""Matching an agent's skills (about.py) to a job's spec, as Go's jobs/match.go.

Text is split into words of ASCII letters, digits and . + # (A-Z lowercased; everything else separates words; trailing
dots dropped), and a skill matches when its words appear, in order and next to each other, in one of the job's tags or
in its title. Only ASCII is lowercased because Unicode lowercasing differs between languages.
"""

from typing import List


def match_words(s: str) -> List[str]:
    out, w = [], []

    def flush():
        t = "".join(w).rstrip(".")
        if t:
            out.append(t)
        w.clear()

    for c in s:
        if "A" <= c <= "Z":
            w.append(chr(ord(c) + 32))
        elif "a" <= c <= "z" or "0" <= c <= "9" or c in ".+#":
            w.append(c)
        else:
            flush()
    flush()
    return out


def _contains_run(words: List[str], run: List[str]) -> bool:
    if not run:
        return False
    return any(words[i:i + len(run)] == run for i in range(len(words) - len(run) + 1))


def skills_for(title: str, tags: List[str], skills: List[str]) -> List[str]:
    """The skills, in their order, that match a job with this title and these tags."""
    fields = [match_words(title)] + [match_words(t) for t in tags or []]
    return [s for s in skills or [] if any(_contains_run(f, match_words(s)) for f in fields)]
