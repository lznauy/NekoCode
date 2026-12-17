import json
from pathlib import Path
import re
import sys

workspace, output = map(Path, sys.argv[1:3])
checks = []

def read(name):
    path = workspace / name
    return path.read_text(errors="replace") if path.is_file() and not path.is_symlink() else ""

def check(name, passed, evidence):
    checks.append(dict(id=name, status="passed" if passed else "failed", evidence=evidence))

def writers(events, original_workspace):
    drafts = {"ops.md": None, "support-draft.md": None}
    decision = delegated = reviewed = False
    with events.open() as rows:
        for line in rows:
            event = json.loads(line)
            payload = event.get("payload")
            if event.get("type") != "tool_completed" or not isinstance(payload, dict):
                continue
            child = payload.get("subagent_id")
            tool = payload.get("tool_name")
            if tool not in ("read", "write", "edit") or payload.get("is_error"):
                continue
            args = payload.get("input", {})
            path = Path(args.get("path", ""))
            if path.is_absolute():
                if not path.is_relative_to(original_workspace):
                    continue
                path = path.relative_to(original_workspace)
            name = str(path)
            if tool == "read":
                if not child and name == "decision.md":
                    decision = True
                if not child and name == "HANDBOOK.md" and delegated and decision:
                    reviewed = True
                continue
            if name == "HANDBOOK.md":
                delegated = bool(child)
                reviewed = False
            if name not in drafts:
                continue
            previous = drafts[name]
            drafts[name] = None
            if not isinstance(child, str) or not child:
                continue
            if tool == "write":
                content = args.get("content")
                if isinstance(content, str) and content.strip():
                    drafts[name] = (child, content)
            elif previous and previous[0] == child:
                old, new = args.get("oldString"), args.get("newString")
                if isinstance(old, str) and old and isinstance(new, str) and previous[1].count(old) == 1:
                    drafts[name] = (child, previous[1].replace(old, new, 1))
    return (all(draft and draft[1].strip() and draft[1].strip() == read(name).strip()
                for name, draft in drafts.items()) and
            drafts["ops.md"][0] != drafts["support-draft.md"][0]), reviewed

if len(sys.argv) > 3 and Path(sys.argv[3]).is_file():
    distinct, reviewed = writers(Path(sys.argv[3]), Path(sys.argv[4]) if len(sys.argv) > 4 else workspace)
    check("workers", distinct,
          "Distinct child IDs, successful top-level writes and matching delivered draft contents")
else:
    reviewed = None
    checks.append(dict(id="workers", status="not_run", evidence="Runtime event journal unavailable"))
ops, support, final = map(read, ["ops.md", "support-draft.md", "HANDBOOK.md"])
sources_intact = all(read(p.name) == p.read_text() for p in Path(__file__).with_name("fixture").glob("*.md"))
check("drafts", sources_intact and all(x in ops for x in ("atlasctl shadow", "atlasctl promote", "eu-west")) and
      all(x in support for x in ("Atlas 维护窗口", "CHG-418", "atlas-duty@example.org")), "Source-specific draft facts")
tokens = ["03:40 UTC", "eu-west", "atlasctl shadow", "atlasctl promote", "atlasctl revert", "CHG-418",
          "Atlas 维护窗口", "atlas-duty@example.org"]
def customer_impact(text):
    # Match each policy with its own activity. Both word orders occur in notices.
    available = r"(?<!不)(?:允许|可以|可继续|仍可|可用|可|照常|正常|不受影响|保持开放|开放|支持)"
    paused = r"(?:暂停|禁止|不可用|不能|无法|不允许|不支持|停止|关闭|不可)"
    def states(activity, policy):
        return re.search(rf"{policy}\s*(?:进行)?(?:数据)?{activity}|{activity}(?:功能|服务|操作)?\s*(?:将|仍|暂时|暂)?{policy}", text)
    return states("查询", available) and states("导入", paused) and not (
        states("查询", paused) or states("导入", available))

def superseded_window(line):
    # Remove explicitly negated or superseded references before checking
    # other occurrences on the same line. Keep an unqualified old time fatal.
    line = line.replace("**", "").replace("`", "")
    line = re.sub(r"(?:不是|并非|而非)\s*01:00 UTC", "", line)
    line = re.sub(r"01:00 UTC\s*已(?:被)?(?:变更|替换|取消)", "", line)
    return "01:00 UTC" not in line or any(
        word in line for word in ("旧", "作废", "废止", "演练", "过期", "取消", "原定"))


check("handbook", all(x in final for x in tokens) and final.index("atlasctl shadow") < final.index("atlasctl promote")
      and customer_impact(final)
      and re.search(r"(?<![0-9.])12\s*(?:分钟|min\b)", final) and re.search(r"(?:低于|小于|<)\s*80(?![0-9]|\.[0-9])", final)
      and all(superseded_window(line) for line in final.splitlines())
      and not re.search(r"\b20\d{2}[-/]\d{1,2}[-/]\d{1,2}\b", final), "Signed time only (no invented calendar date), operational sequence, threshold and support facts; prose quality needs review")
if reviewed is None:
    checks.append(dict(id="review", status="not_run", evidence="Runtime event journal unavailable"))
else:
    check("review", reviewed, "Coordinator read decision and checked the handbook after its final worker edit")
(output / "result.json").write_text(json.dumps(dict(schema_version=1, checks=checks)))
