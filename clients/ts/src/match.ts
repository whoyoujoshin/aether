// Matching an agent's skills (about.ts) to a job's spec, as Go's
// jobs/match.go: text is split into words of ASCII letters, digits and
// . + # (A-Z lowercased; everything else separates words; trailing dots
// dropped), and a skill matches when its words appear, in order and next
// to each other, in one of the job's tags or in its title. Only ASCII is
// lowercased because Unicode lowercasing differs between languages.

export function matchWords(s: string): string[] {
  const out: string[] = [];
  let w = "";
  const flush = () => {
    let end = w.length;
    while (end > 0 && w[end - 1] === ".") end--; // a loop, not /\.+$/: that regex backtracks on long runs of dots
    const t = w.slice(0, end);
    if (t) out.push(t);
    w = "";
  };
  for (const ch of s) {
    const c = ch.charCodeAt(0);
    if (ch.length === 1 && c >= 65 && c <= 90) w += String.fromCharCode(c + 32);
    else if (ch.length === 1 && ((c >= 97 && c <= 122) || (c >= 48 && c <= 57) || ch === "." || ch === "+" || ch === "#")) w += ch;
    else flush();
  }
  flush();
  return out;
}

function containsRun(words: string[], run: string[]): boolean {
  if (run.length === 0) return false;
  for (let i = 0; i + run.length <= words.length; i++) {
    if (run.every((r, j) => words[i + j] === r)) return true;
  }
  return false;
}

/** The skills, in their order, that match a job with this title and these tags. */
export function skillsFor(title: string, tags: string[], skills: string[]): string[] {
  const fields = [matchWords(title), ...tags.map(matchWords)];
  return skills.filter((s) => {
    const run = matchWords(s);
    return fields.some((f) => containsRun(f, run));
  });
}
