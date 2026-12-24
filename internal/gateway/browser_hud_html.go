package gateway

// This is an OS overlay, not a script injected into visited pages. All dynamic
// values arrive through native Dispatch and are rendered as plain text.
const browserHUDHTML = `<!DOCTYPE html><html><head><meta charset="utf-8">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'">
<style>
*{box-sizing:border-box;user-select:none;-webkit-user-select:none}body{margin:3px 5px;background:transparent;color:#f6f8fa;font:12px system-ui,sans-serif}
main{height:46px;border-radius:16px;background:#161c27f5;border:1px solid #ffffff30;display:flex;align-items:center;padding:0 9px;gap:9px;cursor:grab}
b{font-weight:650}i{width:9px;height:9px;flex:none;background:#a7b1c0;border-radius:50%}
[data-mode=active] i,[data-mode=recent] i{background:#65b4ff;box-shadow:0 0 0 3px #489bff2b}
[data-mode=pending] i,[data-mode=waiting] i{background:#ffc567}[data-mode=manual] i{background:#43dfac}
@media(prefers-reduced-motion:no-preference){[data-mode=active] i{animation:pulse 1s ease-in-out infinite alternate}@keyframes pulse{to{box-shadow:0 0 0 5px #489bff08}}}
section{min-width:0;flex:1}div,small{display:block;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}small{font-size:11px;color:#c2ccda}
button{border:0;border-radius:9px;font:inherit;font-weight:550;padding:6px 9px;cursor:pointer;background:#314c6b;color:#dbeeff;white-space:nowrap}
button:hover{filter:brightness(1.3)}button:disabled{opacity:.5;cursor:wait}#stop{background:#502d37;color:#ffb9bd}#next{background:#ffffff14;color:#fff}
</style></head><body><main><i></i><section><div><b id="label"></b> · <bdi id="owner"></bdi></div><small></small></section>
<button hidden id="next"></button><button id="control"></button><button id="stop"></button></main><script>
(()=>{
const $=s=>document.querySelector(s), zh=navigator.language.toLowerCase().startsWith('zh');
const words=zh?{active:'正在操作',recent:'刚刚操作',idle:'已连接',manual:'你正在控制',pending:'正在交接',take:'接管',resume:'交还 AI',stop:'停止',next:'切换浏览器',hint:'停止此浏览器的自动化，保留页面。在预览中交还 AI 后才能继续'}:
{active:'Controlling',recent:'Just acted',idle:'Connected',manual:'You have control',pending:'Handing over',take:'Take over',resume:'Return to AI',stop:'Stop',next:'Switch browser',hint:'Stop automation for this browser, keeping tabs open. Return control in the preview to resume.'};
words.waiting=zh?'等待确认':'Waiting for input';
const post=m=>{const raw=JSON.stringify(m); if(window.webkit?.messageHandlers?.hoxiOverlay) window.webkit.messageHandlers.hoxiOverlay.postMessage(raw); else window.chrome?.webview?.postMessage(raw)};
let rows=[],pinned='',row;
function render(){
  row=rows.find(r=>r.id===pinned)||rows.find(r=>r.status==='active')||rows[0]; if(!row)return;
  $('main').dataset.mode=row.status; $('#label').textContent='Hoxi · '+words[row.status];
  $('#owner').textContent=row.session; $('small').textContent=row.target; $('section').title=row.session+' — '+row.target;
  $('#control').textContent=row.status==='manual'?words.resume:words.take; $('#stop').textContent=words.stop; $('#stop').title=words.hint;
  $('#control').disabled=row.status==='pending';
  $('#next').hidden=rows.length<2; $('#next').title=words.next; $('#next').textContent=(rows.indexOf(row)+1)+' / '+rows.length;
}
$('#next').onclick=()=>{pinned=rows[(rows.indexOf(row)+1)%rows.length].id;render()};
for(const id of ['control','stop']){
  const btn=$('#'+id); let down;
  btn.onpointerdown=()=>{down=row};
  btn.onclick=e=>{if(!row||(e.detail&&down?.id!==row.id))return;post({id:row.id,command:id==='stop'?'stop':row.status==='manual'?'resume':'take'})};
}
$('main').onmousedown=e=>{if(!e.target.closest('button'))post({__hoxiNativeDrag:true})};
window.__hoxiOverlayReceive=payload=>{rows=typeof payload==='string'?JSON.parse(payload):payload;render()};
post({command:'ready'});
})();</script></body></html>`
