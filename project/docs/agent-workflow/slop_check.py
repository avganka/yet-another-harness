"""Zero-dependency local detector for Russian and English AI-slop markers."""
import argparse
import re
import sys
from pathlib import Path

MARKERS = (
    ("chatbot-filler", re.compile(r"(?:^|\b)(?:вот вариант|отличный вопрос|давайте разбер[её]мся|хотите,\s*я\s+сделаю|here(?:'s| is) a (?:draft|version)|certainly!|great question!)", re.IGNORECASE)),
    ("empty-intro", re.compile(r"\b(?:в современном мире|в эпоху|в условиях стремительно|in today'?s (?:fast-paced|modern) world)\b", re.IGNORECASE)),
    ("filler-phrase", re.compile(r"\b(?:стоит отметить,?\s+что|важно подчеркнуть,?\s+что|следует отметить,?\s+что|нельзя не отметить|it(?:'s| is) worth noting that|it is important to note)\b", re.IGNORECASE)),
    ("bureaucratic", re.compile(r"\b(?:играет ключевую роль|комплексн\w+\s+подход\w*|в рамках данн\w+|осуществля\w+\s+\w+ие|является мощным инструментом)\b", re.IGNORECASE)),
    ("neuro-trope", re.compile(r"\b(?:бесшовн\w+|выводит\s+\S+\s+на новый уровень|раскрыва\w+\s+потенциал|трансформиру\w+\s+подход|delve into|seamless(?:ly)?|game[- ]changer|unlock(?:ing)? the potential)\b", re.IGNORECASE)),
    ("contrast-cliche", re.compile(r"\bне просто\s+[^.,;!?]{2,40},\s*а\s+(?:настоящ|цел|полноценн)", re.IGNORECASE)),
)


def scan_text(text):
    """Return list of (line_number, category, matched_snippet) tuples."""
    findings = []
    for lineno, line in enumerate(text.splitlines(), 1):
        for category, rx in MARKERS:
            match = rx.search(line)
            if match:
                findings.append((lineno, category, match.group(0).strip()))
    return findings


def scan_file(path):
    return scan_text(Path(path).read_text(encoding="utf-8", errors="replace"))


def main():
    parser = argparse.ArgumentParser(description="Scan files for AI-slop markers.")
    parser.add_argument("files", nargs="+", help="Paths to text, markdown, or UI files.")
    args = parser.parse_args()
    total = 0
    for raw in args.files:
        findings = scan_file(raw)
        for lineno, category, snippet in findings:
            print(f"{raw}:{lineno}: [{category}] {snippet}")
            total += 1
    if total == 0:
        print("CLEAN")
    return 1 if total else 0


if __name__ == "__main__":
    sys.exit(main())
