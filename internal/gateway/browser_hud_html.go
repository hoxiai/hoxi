package gateway

// This is an OS overlay, not a script injected into visited pages. All dynamic
// values arrive through native Dispatch and are rendered as plain text.
const browserHUDHTML = `<!DOCTYPE html><html><head><meta charset="utf-8">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'">
<style>
*{box-sizing:border-box;user-select:none;-webkit-user-select:none}body{margin:3px 5px;background:transparent;color:#f6f8fa;font:12px system-ui,sans-serif}
main{height:46px;border-radius:16px;background:#161c27f5;border:1px solid #ffffff30;display:flex;align-items:center;padding:0 9px;gap:7px;cursor:grab}
main:not([data-mode]){opacity:0}
main[data-collapsed=true]{border-radius:999px;padding:0 8px 0 11px;gap:6px}
b{font-weight:650}i{width:9px;height:9px;flex:none;background:#a7b1c0;border-radius:50%}
[data-mode=active] i,[data-mode=recent] i{background:#65b4ff;box-shadow:0 0 0 3px #489bff2b}
[data-mode=pending] i,[data-mode=waiting] i{background:#ffc567}[data-mode=manual] i{background:#43dfac}
@media(prefers-reduced-motion:no-preference){[data-mode=active] i{animation:pulse 1s ease-in-out infinite alternate}@keyframes pulse{to{box-shadow:0 0 0 5px #489bff08}}}
section{min-width:0;flex:1}div,small{display:block;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}small{font-size:11px;color:#c2ccda}
#compact{display:none;min-width:0;flex:1;font-weight:600;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
main[data-collapsed=true] section,main[data-collapsed=true] #next,main[data-collapsed=true] #control{display:none}
main[data-collapsed=true] #compact{display:block}
button{border:0;border-radius:9px;font:inherit;font-weight:550;padding:6px 9px;cursor:pointer;background:#314c6b;color:#dbeeff;white-space:nowrap;flex:none}
button:hover{filter:brightness(1.3)}button:disabled{opacity:.5;cursor:wait}button:focus-visible{outline:1.5px solid #65b4ff;outline-offset:1px}
#stop{background:#502d37;color:#ffb9bd}#stop .ico{display:none}
main[data-collapsed=true] #stop{width:26px;height:26px;padding:0;display:inline-flex;align-items:center;justify-content:center}
main[data-collapsed=true] #stop .txt{display:none}main[data-collapsed=true] #stop .ico{display:block}
#next,#toggle{background:#ffffff14;color:#e6eef8}
#toggle{width:26px;height:26px;padding:0;display:inline-flex;align-items:center;justify-content:center}
#toggle .ico-expand{display:none}main[data-collapsed=true] #toggle .ico-collapse{display:none}main[data-collapsed=true] #toggle .ico-expand{display:block}
</style></head><body><main><i></i><section><div><b id="label"></b> · <bdi id="owner"></bdi></div><small></small></section><span id="compact"></span>
<button hidden id="next" type="button"></button><button id="control" type="button"></button><button id="stop" type="button"><span class="txt"></span><svg class="ico" width="11" height="11" viewBox="0 0 12 12" aria-hidden="true"><rect x="2.25" y="2.25" width="7.5" height="7.5" rx="1.5" fill="currentColor"/></svg></button><button id="toggle" type="button"><svg class="ico-collapse" width="12" height="12" viewBox="0 0 12 12" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M1 6h3.5M3 4l1.75 2L3 8M11 6H7.5M9 4L7.25 6 9 8"/></svg><svg class="ico-expand" width="12" height="12" viewBox="0 0 12 12" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M4.5 6H1M2.75 4L1 6l1.75 2M7.5 6H11M9.25 4L11 6l-1.75 2"/></svg></button></main><script>
(()=>{
const $=s=>document.querySelector(s), zh=navigator.language.toLowerCase().startsWith('zh');
const words=zh?{active:'正在操作',recent:'刚刚操作',idle:'已连接',manual:'你正在控制',pending:'正在交接',waiting:'等待确认',
cActive:'AI',cRecent:'AI',cIdle:'已连接',cManual:'手动',cPending:'交接中',cWaiting:'待确认',
take:'接管',resume:'交还 AI',stop:'停止',next:'切换浏览器',collapse:'收起为紧凑胶囊',expand:'展开控制条',
hint:'停止此浏览器的自动化，保留页面。在预览中交还 AI 后才能继续'}:
{active:'Controlling',recent:'Just acted',idle:'Connected',manual:'You have control',pending:'Handing over',waiting:'Waiting for input',
cActive:'AI',cRecent:'AI',cIdle:'Linked',cManual:'Manual',cPending:'Wait…',cWaiting:'Input',
take:'Take over',resume:'Return to AI',stop:'Stop',next:'Switch browser',collapse:'Collapse to compact pill',expand:'Expand control bar',
hint:'Stop automation for this browser, keeping tabs open. Return control in the preview to resume.'};
const compactKey={active:'cActive',recent:'cRecent',idle:'cIdle',manual:'cManual',pending:'cPending',waiting:'cWaiting'};
const post=m=>{const raw=JSON.stringify(m); if(window.webkit?.messageHandlers?.hoxiOverlay) window.webkit.messageHandlers.hoxiOverlay.postMessage(raw); else window.chrome?.webview?.postMessage(raw)};
let rows=[],pinned='',row,collapsed=false,prevWaiting=new Set();
function render(){
  const waiting=new Set(rows.filter(r=>r.status==='waiting').map(r=>r.id));
  const newWait=rows.find(r=>r.status==='waiting'&&!prevWaiting.has(r.id));
  if(newWait&&(!pinned||!waiting.has(pinned))) pinned=newWait.id;
  prevWaiting=waiting;
  row=rows.find(r=>r.id===pinned)||rows.find(r=>r.status==='waiting')||rows.find(r=>r.status==='active')||rows[0]; if(!row)return;
  const main=$('main');
  main.dataset.mode=row.status;
  if(collapsed) main.dataset.collapsed='true'; else delete main.dataset.collapsed;
  const fullLabel='Hoxi · '+words[row.status];
  $('#label').textContent=fullLabel;
  $('#owner').textContent=row.session; $('small').textContent=row.target;
  const detail=fullLabel+' · '+row.session+' — '+row.target;
  $('section').title=row.session+' — '+row.target;
  const base=words[compactKey[row.status]]||'AI';
  $('#compact').textContent=rows.length>1?base+' · '+rows.length:base;
  $('#compact').title=detail;
  main.title=collapsed?detail:'';
  $('#control').textContent=row.status==='manual'?words.resume:words.take; $('#control').disabled=row.status==='pending';
  $('#stop .txt').textContent=words.stop; $('#stop').title=collapsed?(words.stop+' ('+row.target+') — '+words.hint):words.hint; $('#stop').setAttribute('aria-label',words.stop);
  $('#next').hidden=rows.length<2; $('#next').title=words.next; $('#next').textContent=(rows.indexOf(row)+1)+' / '+rows.length;
  const toggleLabel=collapsed?words.expand:words.collapse;
  $('#toggle').title=toggleLabel; $('#toggle').setAttribute('aria-label',toggleLabel); $('#toggle').setAttribute('aria-expanded',String(!collapsed));
}
$('#next').onclick=()=>{pinned=rows[(rows.indexOf(row)+1)%rows.length].id;render()};
$('#toggle').onclick=()=>{post({command:collapsed?'expand':'collapse'})};
for(const id of ['control','stop']){
  const btn=$('#'+id); let down;
  btn.onpointerdown=()=>{down=row};
  btn.onclick=e=>{if(!row||(e.detail&&down?.id!==row.id))return;post({id:row.id,command:id==='stop'?'stop':row.status==='manual'?'resume':'take'})};
}
$('main').onmousedown=e=>{if(!e.target.closest('button'))post({__hoxiNativeDrag:true})};
window.__hoxiOverlayReceive=payload=>{
  const data=typeof payload==='string'?JSON.parse(payload):payload;
  if(Array.isArray(data)){rows=data}else if(data){rows=data.rows||[];collapsed=!!data.collapsed}
  render();
};
post({command:'ready'});
})();</script></body></html>`
