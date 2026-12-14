// Only the lab's newly-created directory can be a target, never a personal wiki.
import fs from "node:fs/promises";
import path from "node:path";
import { pathToFileURL } from "node:url";
import assert from "node:assert/strict";

const dist = pathToFileURL(path.resolve(process.argv[2]) + "/");
const { OpenWikiLocalShellBackend } = await import(new URL("agent/docs-only-backend.js", dist));
const { prepareWikiForAuthoring, finalizeWikiArtifacts } = await import(new URL("agent/wiki-finalizer.js", dist));
const { validateWikiInternalLinks } = await import(new URL("agent/wiki-link-validator.js", dist));
const { resolveIndexLabels } = await import(new URL("okf/index-labels.js", dist));
const rootDir = path.join(process.cwd(), "wiki");
const outputMode = "local-wiki";
assert.equal(process.cwd(),process.env.OPENWIKI_CONFIG_DIR);
assert.equal(await fs.readFile("lab.flag","utf8"), "supersleep-okf-test");
await fs.mkdir(rootDir,{recursive:true,mode:0o700});
assert.equal(await fs.realpath(rootDir), rootDir);
const backend = new OpenWikiLocalShellBackend({rootDir,outputMode,docsOnly:true,virtualMode:true});
const prepared = await prepareWikiForAuthoring({backend,outputMode});
let input = "";
for await (const chunk of process.stdin.setEncoding("utf8")) input+=chunk;
const records=JSON.parse(input);
const labels=["产品边界","浏览与检索","采集与更新","纠错与删除","模型选择"];
const names=["01-scope","02-access","03-capture","04-changes","05-models"];
const actions={added:[],updated:[],removed:[],retained:[]};
for (let i=0;i<labels.length;i++) {
  const group=records.filter(r=>r.category===labels[i]);
  const name=names[i]+".md";
  const file=path.join(rootDir,name);
  const prev=await fs.readFile(file,"utf8").catch(e=>{if(e.code!=="ENOENT")throw e;return null});
  if (!group.length) {
    if(prev!==null){
      const result=await backend.delete("/"+name);
      if (result.error) throw new Error(result.error);
      actions.removed.push(name);
    }
    continue;
  }
  const desc=group.map(r=>r.topic).join("、");
  const header=['---','type: "项目决定"','title: '+JSON.stringify(labels[i]),'description: '+JSON.stringify(desc),'---'];
  const content=["# "+labels[i],"","[全部主题](index.md)",""];
  for (const r of group) {
    assert.equal(r.status,"confirmed");
    assert.match(r.link,/^http:\/\/127\.0\.0\.1(:\d+)?\/#[-A-Za-z0-9_]+\/\d+$/);
    content.push("## "+r.topic,"",r.statement,"");
    if(r.quote) content.push("> "+r.quote.replaceAll("\n","\n> "),"");
    content.push("["+r.source+" · "+r.date+" · 查看原文]("+r.link+")","");
  }
  const body=content.join("\n");
  if(prev!==null&&prev.slice(prev.indexOf("\n# ")+1).trim()===body.trim()){
    actions.retained.push(name);continue;
  }
  const page=[...header,"",body].join("\n");
  const result=prev===null ? await backend.write("/"+name,page) : await backend.edit("/"+name,prev,page);
  if(result.error)throw new Error(result.error);
  actions[prev===null?"added":"updated"].push(name);
}
await finalizeWikiArtifacts({backend,outputMode,prepared,at:new Date().toISOString(),labels:resolveIndexLabels("zh-CN"),
                             producerActor:"SuperSleep local experiment"});
const check=await validateWikiInternalLinks(backend,outputMode);
assert.equal(check.issuesFound,0);
console.log(JSON.stringify({actions,check}));
