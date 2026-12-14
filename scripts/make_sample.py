"""Generate a synthetic ChatGPT export, including a regenerated answer."""

import datetime as dt
import json
from pathlib import Path


def chat(key, title, date, *messages):
    ts = dt.datetime.fromisoformat(date + "+08:00").timestamp()
    mapping = {"root": {"parent": None, "message": None}}
    for seq, (role, text) in enumerate(messages):
        mapping[str(seq)] = {
            "parent": str(seq - 1) if seq else "root",
            "message": {
                "id": str(seq),
                "author": {"role": role},
                "create_time": ts + seq * 70,
                "content": {"content_type": "text", "parts": [text]},
            },
        }
    if key == "sync":
        mapping["discarded"] = {
            "parent": "0",
            "message": {
                "author": {"role": "assistant"},
                "content": {
                    "content_type": "text",
                    "parts": ["过期分支：始终用整份文件覆盖本地修改。"],
                },
            },
        }
    return {
        "title": title,
        "id": "sample-" + key,
        "create_time": ts,
        "update_time": ts + len(messages) * 70,
        "mapping": mapping,
        "current_node": str(len(messages) - 1),
    }


data = [
    chat(
        "sync",
        "离线笔记的增量同步方案",
        "2026-12-10T14:08:00",
        (
            "user",
            "我想让笔记在地铁里也能随手写。手机和电脑都改过同一段文字，恢复网络后，怎样才能保证内容不丢？",
        ),
        (
            "assistant",
            "可以把同步拆成三个步骤。\n\n1. 本地先写入。每次修改同时写入笔记和待发送队列，给操作分配唯一标识。\n2. 联网后增量推送。服务端按操作标识去重，只返回游标之后的新变化。\n3. 遇到冲突保留两份。共同版本不同、且双方都改了正文时，保留冲突副本，由你选择要合并的内容。",
        ),
        (
            "user",
            "就按这个方案做。第一版保留冲突副本，先不做自动合并。同步失败时本地编辑不能被阻塞。",
        ),
        (
            "assistant",
            "实施计划\n\n先验证断网写入和重启恢复，再验证重复提交只生效一次。最后让两台设备离线修改同一条笔记，确认恢复连接后两份内容都能找回。",
        ),
    ),
    chat(
        "index",
        "语义检索与关键词搜索的边界",
        "2026-12-09T20:15:00",
        ("user", "搜索一段读过的文字，记得意思却想不起原话，怎么提高命中率？"),
        (
            "assistant",
            "可以同时保留两条检索路径。关键词适合找原始编号和专有名词，向量相似度适合找不同措辞表达的相同想法。用一组实际问题评估两者合并后的排名。",
        ),
    ),
    chat(
        "reading",
        "读书笔记的三种整理方式",
        "2026-12-08T19:30:00",
        ("user", "读完一本书，怎样把零散的摘录变成自己真正能用的知识？"),
        (
            "assistant",
            "保留原句与页码，写下自己的解释，再补一个能用上它的真实场景。复习时先看场景，尝试回忆后再读原文。",
        ),
    ),
    chat(
        "route",
        "京都散步路线与街区观察",
        "2026-12-07T12:24:00",
        ("user", "想在京都安排一个慢节奏的下午，沿着鸭川散步，尽量少坐车。"),
        (
            "assistant",
            "从出町柳附近出发，沿河岸往南走，途中在长椅休息。过桥后再选一条小巷慢慢逛，傍晚回到河边看光线变化。",
        ),
    ),
    chat(
        "images",
        "相似照片的筛选与归档",
        "2026-12-06T08:42:00",
        ("user", "同一场景按了好几次快门，怎么从连拍中挑选最值得保留的一张？"),
        (
            "assistant",
            "先按拍摄时间分组，再比较清晰度、人物表情和构图。相似度只用于分组，最后保留哪一帧由人决定。",
        ),
    ),
    chat(
        "audio",
        "从语音随想整理成写作提纲",
        "2026-12-04T22:38:00",
        ("user", "走路时习惯把灵感录下来，但是回家后很少逐条去听。"),
        (
            "assistant",
            "先把录音转成带时间点的文字，把反复出现的主题归为一组。写提纲时给每个要点附上时间点，方便回到原声。",
        ),
    ),
]
p = Path(__file__).resolve().parents[1] / "examples" / "conversations.json"
p.write_text(json.dumps(data, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
