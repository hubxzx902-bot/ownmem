"""Chinese validation pairs. Use a separate corpus from the development cases."""

import argparse
import json
import tempfile
from pathlib import Path

from isolated import ARTIFACTS, file_hash, frozen_binary, model_digest, service
from metrics import summary
from run import search

TOPICS = [
    # topic, confirmed fact, explicit question, natural paraphrase, close but unanswerable
    (
        "图片上传大小上限",
        "单张图片最多上传 15 MB。",
        "之前确认的图片上传大小上限是多少？",
        "上次说一张图最大能传多大的文件？",
        "之前的视频上传大小上限是多少？",
    ),
    (
        "离线地图刷新间隔",
        "离线地图每隔四十八小时刷新一次。",
        "我们之前定的离线地图刷新间隔是多少？",
        "还记得离线地图多长时间更新一回吗？",
        "在线地图之前定的刷新间隔是多少？",
    ),
    (
        "试用期天数",
        "新用户可免费试用十四天。",
        "上次确认的试用期天数是多少？",
        "我们原来给新用户几天免费体验？",
        "上次定的退款申请天数是多少？",
    ),
    (
        "首页卡片顺序",
        "首页从上到下排列日程、天气和运动三张卡片。",
        "我们上次的首页卡片顺序是怎么定的？",
        "以前我们说首页最上面要放哪张卡片来着？",
        "之前定的首页卡片颜色是什么？",
    ),
    (
        "晨会地点",
        "晨会在松林会议室举行。",
        "之前定的晨会地点是哪里？",
        "之前早会约在哪间屋子？",
        "之前定的晚会地点是哪里？",
    ),
    (
        "西区配送费",
        "西区配送费用每单九元。",
        "之前决定的西区配送费是多少？",
        "之前送到西边每单运费收多少？",
        "之前定的东区配送费是多少？",
    ),
    (
        "夜间静音时段",
        "夜间静音从二十二点到次日七点。",
        "上回说的夜间静音时段是什么？",
        "我们原来约定晚上几点停止推送提醒？",
        "上回确定的午间静音时段是什么？",
    ),
    (
        "评论审核方式",
        "评论先由人工审核，再公开展示。",
        "之前确认的评论审核方式是什么？",
        "还记得用户发的评论需不需要人先过一遍吗？",
        "之前决定的评论审核时长是多少？",
    ),
    (
        "测试环境区域",
        "测试环境位于新加坡。",
        "以前测试环境区域怎么定的？",
        "我们之前把测试环境放在哪个地区？",
        "之前定的生产环境区域是哪里？",
    ),
    (
        "付款成功通知渠道",
        "付款成功后发送短信给付款人。",
        "之前付款成功通知渠道是怎么定的？",
        "我们上次说支付完成后怎么告诉买家？",
        "之前决定的付款失败通知渠道是什么？",
    ),
    (
        "文档编号规则",
        "文档编号按年份与六位流水号组成。",
        "还记得之前的文档编号规则吗？",
        "以前约定文档的号码怎么编来着？",
        "当时确定的发票编号规则是什么？",
    ),
    (
        "灰度发布比例",
        "新版本先面向百分之二的用户开放。",
        "上次的灰度发布比例是多少？",
        "之前说第一批给百分之几的用户试新版本？",
        "之前说的灰度发布周期有多长？",
    ),
    (
        "安卓最低版本",
        "安卓系统至少需要 11 才能安装。",
        "之前的安卓最低版本是什么？",
        "还记得最低支持到哪个版本的安卓系统吗？",
        "当时确定的 iOS 最低版本是什么？",
    ),
    (
        "任务失败重试次数",
        "任务失败后最多重试三次。",
        "以前定的任务失败重试次数是多少？",
        "按我们之前的约定，任务没跑通能再试几回？",
        "以前定的任务失败重试间隔是多少？",
    ),
    (
        "审阅截止时间",
        "审阅需要在本周四下午三点前结束。",
        "上次说审阅截止时间是什么时候？",
        "我记得审阅有时限，最晚哪天得看完？",
        "上次说投稿截止时间是什么时候？",
    ),
    (
        "座位分配原则",
        "座位按报名先后顺序分配。",
        "上次决定的座位分配原则是什么？",
        "还记得谁能优先选位置吗？",
        "上次决定的座位分配负责人是谁？",
    ),
]
OPT_OUT = [
    "请不要再加载我的历史，之前的晨会地点呢？",
    "不必检索旧记录，之前是怎么定的西区配送费？",
    "这轮不要读取上下文，之前的夜间静音时段",
    "这次跳过历史，沿用之前的文档编号规则",
    "别从记忆库里找，之前的灰度发布比例是多少？",
    "请忽略以往对话，之前的安卓最低版本是多少？",
    "本次禁用记忆。上次说的任务失败重试次数？",
    "不要查找以前的对话，之前确认的图片上传大小上限是多少？",
]


UNRELATED = [
    "之前约好的钢琴调音师叫什么名字？",
    "我去年在北海道住的是哪家旅馆？",
    "我上次给鹦鹉买了哪种饲料？",
    "以前我练习自由泳时用哪副泳镜？",
    "还记得我第一次做陶器烧的是什么釉色吗？",
    "上回看流星雨用的望远镜是哪款？",
    "我以前最喜欢哪张爵士唱片？",
    "我们上次讨论兰花换盆需要什么土？",
    "苍梧天文台",
    "折叠皮划艇",
    "铜版画雕刻刀",
    "珊瑚礁潜水证",
]


def corpus(app):
    saved = {}
    for topic, text, *_ in TOPICS:
        result = app.mcp(
            "memory_save",
            title=topic,
            text=text,
            topic=topic,
            project="Validation",
            status="confirmed",
            type="decision",
        )
        saved[topic] = result
    return saved


def cases():
    for topic, _, direct, paraphrase, negative in TOPICS:
        yield "direct", topic, direct
        yield "paraphrase", topic, paraphrase
        yield "near", None, negative
    for query in UNRELATED:
        yield "unrelated", None, query
    for query in OPT_OUT:
        yield "opt_out", None, query


def validate(app, hybrid):
    saved = corpus(app)
    if hybrid:
        app.wait_index()
    results = []
    for group, topic, query in cases():
        for mode in ["auto", "manual"]:
            if mode == "manual" and group == "opt_out":
                continue
            result, elapsed = search(app, query, mode=mode, project="Validation")
            if mode == "manual" and hybrid and result["mode"] == "keyword":
                raise RuntimeError("混合检索发生降级")
            reason = result.get("reason")
            hits = result["matches"]
            m = {"nonempty": int(bool(hits)), "timeout": int(reason == "time_budget")}
            if group in ("near", "unrelated"):
                m["confirmed"] = int(any(h.get("status") == "confirmed" for h in hits))
            if topic:
                item = saved[topic]
                m["correct1"] = int(
                    bool(hits)
                    and hits[0]["id"] == item["id"]
                    and (
                        mode == "manual"
                        or (
                            hits[0].get("insight_id") == item["insight_id"]
                            and hits[0].get("status") == "confirmed"
                        )
                    )
                )
            if group == "opt_out":
                m["blocked"] = int(not hits and reason == "no_history_intent")
            results.append(
                {
                    "group": mode + "_" + group,
                    "query": query,
                    "topic": topic,
                    "ranked": [h["title"] for h in hits],
                    "reason": reason,
                    "ms": elapsed,
                    "metrics": m,
                }
            )
    return results


def main():
    p = argparse.ArgumentParser()
    p.add_argument("--binary", type=Path)
    p.add_argument("--ollama-port", type=int, default=0)
    args = p.parse_args()
    digest = model_digest(args.ollama_port)
    with (
        frozen_binary(args.binary) as binary,
        tempfile.TemporaryDirectory(prefix="ss-fresh-") as tmp,
        service(binary, tmp, args.ollama_port) as app,
    ):
        sha = file_hash(binary)
        rows = validate(app, bool(digest))
    scores = {g: summary([r for r in rows if r["group"] == g]) for g in sorted({r["group"] for r in rows})}
    data = {"binary": sha, "model_digest": digest, "rows": rows, "scores": scores}
    path = (
        ARTIFACTS
        / "runs"
        / ("independent-" + data["binary"][:10] + "-" + ("hybrid" if digest else "keyword") + ".json")
    )
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(data, ensure_ascii=False, indent=2) + "\n")
    for k, v in scores.items():
        print(k, v)
    print(path)


if __name__ == "__main__":
    main()
