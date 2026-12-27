const PP = 25;
let D = {domains:[], queue:[], recent:[], stats:{}};
let pg = {d:1, q:1, r:1};
let settingsTouched = false;

// Вкладки
document.querySelectorAll('.tab').forEach(b => b.onclick = () => {
  document.querySelectorAll('.tab').forEach(x=>x.classList.remove('on'));
  document.querySelectorAll('.panel').forEach(x=>x.classList.remove('on'));
  b.classList.add('on'); document.getElementById(b.dataset.p).classList.add('on');
});

// Чипы-фильтры: можно выбрать НЕСКОЛЬКО значений; ни одного = все.
function chipSet(containerId, onchange){
  const el = document.getElementById(containerId);
  el.querySelectorAll('.chip').forEach(c => c.onclick = () => {
    c.classList.toggle('on'); onchange();
  });
  return () => [...el.querySelectorAll('.chip.on')].map(c => c.dataset.v);
}
const zoneSel   = chipSet('dZone',   ()=>{pg.d=1;renderDomains();});
const statusSel = chipSet('dStatus', ()=>{pg.d=1;renderDomains();});
const typeSel   = chipSet('qType',   ()=>{pg.q=1;renderQueue();});
document.getElementById('dSearch').oninput = ()=>{pg.d=1;renderDomains();};
['sWorkers','sDomainlimit','sProbe','sDelay','sRecrawl']
  .forEach(id=>document.getElementById(id).oninput=()=>settingsTouched=true);

function esc(s){const d=document.createElement('div');d.textContent=s??'';return d.innerHTML;}
function ts(u){ if(!u) return '—'; return new Date(u*1000).toLocaleString('ru-RU',{day:'2-digit',month:'2-digit',hour:'2-digit',minute:'2-digit',second:'2-digit'});}
function dur(sec){ if(!sec) return '—'; if(sec<120) return sec+' с'; if(sec<7200) return Math.round(sec/60)+' мин'; if(sec<172800) return (sec/3600).toFixed(1)+' ч'; return (sec/86400).toFixed(1)+' д'; }
function pager(el, total, cur, cb){
  el.innerHTML=''; const pages=Math.ceil(total/PP)||1; if(pages<2) return;
  const mk=(n,txt,curc)=>{const b=document.createElement('button');b.textContent=txt||n;
    if(curc)b.classList.add('cur'); b.onclick=()=>cb(n); el.appendChild(b);};
  if(cur>1)mk(cur-1,'‹');
  for(let p=Math.max(1,cur-3);p<=Math.min(pages,cur+3);p++)mk(p,null,p===cur);
  if(cur<pages)mk(cur+1,'›');
}

function renderDomains(){
  const s=document.getElementById('dSearch').value.toLowerCase();
  const zones=zoneSel(), sts=statusSel();
  const f=D.domains.filter(d=>
    (!s || d.Host.toLowerCase().includes(s)) &&
    (zones.length===0 || zones.includes(d.Zone)) &&
    (sts.length===0 || sts.includes(d.Status)));
  document.getElementById('dCount').textContent = f.length+' из '+D.domains.length;
  const rows=f.slice((pg.d-1)*PP, pg.d*PP).map(d=>
    '<tr><td>'+esc(d.Host)+'</td><td>.'+esc(d.Zone)+'</td><td><span class="st '+esc(d.Status)+'">'+esc(d.Status)+'</span></td>'+
    '<td>'+d.Pages+'</td><td>'+(d.Status==='probing'?d.Probed:'—')+'</td></tr>').join('');
  document.getElementById('dBody').innerHTML=rows||'<tr><td colspan=5 class="muted">пусто</td></tr>';
  pager(document.getElementById('dPager'), f.length, pg.d, n=>{pg.d=n;renderDomains();});
}

function renderQueue(){
  const types=typeSel();
  const f=D.queue.filter(q=>{
    const t = q.Recrawl ? 'recrawl' : 'new';
    return types.length===0 || types.includes(t);
  });
  document.getElementById('qCount').textContent='показаны первые '+D.queue.length+' из '+(D.stats.queue_len||0)+' в очереди';
  const rows=f.slice((pg.q-1)*PP, pg.q*PP).map(q=>
    '<tr><td class="url">'+esc(q.URL)+'</td><td>'+q.Depth+'</td><td>'+(q.Recrawl?'переобход':'новая')+'</td></tr>').join('');
  document.getElementById('qBody').innerHTML=rows||'<tr><td colspan=3 class="muted">пусто</td></tr>';
  pager(document.getElementById('qPager'), f.length, pg.q, n=>{pg.q=n;renderQueue();});
}

function renderRecent(){
  const rows=D.recent.slice((pg.r-1)*PP, pg.r*PP).map(d=>
    '<tr><td class="url"><a href="'+esc(d.URL)+'" target="_blank" rel="noopener">'+esc(d.URL)+'</a></td>'+
    '<td>'+esc(d.Title)+'</td><td>'+ts(d.LastVisit)+'</td><td>'+dur(d.Interval)+'</td></tr>').join('');
  document.getElementById('rBody').innerHTML=rows||'<tr><td colspan=4 class="muted">пусто</td></tr>';
  pager(document.getElementById('rPager'), D.recent.length, pg.r, n=>{pg.r=n;renderRecent();});
}

function renderTop(){
  const s=D.stats, on=D.daemon_on, badge=document.getElementById('state');
  document.getElementById('cDocs').textContent=D.docs??'—';
  document.getElementById('cQueue').textContent=s.queue_len??'—';
  document.getElementById('cIndexed').textContent=s.indexed??'—';
  document.getElementById('cRemoved').textContent=s.removed??'—';
  document.getElementById('cWorkers').textContent=s.workers??'—';
  document.getElementById('cDomains').textContent=D.domains.length;
  badge.className='badge '+(on?(s.paused?'pause':'run'):'off');
  badge.textContent=on?(s.paused?'⏸ на паузе':'● индексирует'):'демон выключен';
  document.getElementById('btnPause').style.display=(on&&!s.paused)?'':'none';
  document.getElementById('btnResume').style.display=(on&&s.paused)?'':'none';
  if(on&&!settingsTouched){
    document.getElementById('sWorkers').value=s.workers;
    document.getElementById('sDomainlimit').value=s.domain_limit;
    document.getElementById('sProbe').value=s.probe_limit;
    document.getElementById('sDelay').value=s.delay_ms;
    document.getElementById('sRecrawl').value=(s.recrawl_sec/3600).toFixed(2);
  }
}

async function load(){
  try{
    const r=await fetch('/admin/data.json'); D=await r.json();
    renderTop(); renderDomains(); renderQueue(); renderRecent();
  }catch(e){ document.getElementById('state').textContent='нет связи'; }
}
async function control(action){
  await fetch('/admin/control',{method:'POST',headers:{'Content-Type':'application/x-www-form-urlencoded'},body:'action='+action});
  load();
}
async function saveSettings(ev){
  ev.preventDefault();
  const body=new URLSearchParams({
    workers:document.getElementById('sWorkers').value,
    domainlimit:document.getElementById('sDomainlimit').value,
    probe:document.getElementById('sProbe').value,
    delay:document.getElementById('sDelay').value,
    recrawl_h:document.getElementById('sRecrawl').value});
  await fetch('/admin/settings',{method:'POST',headers:{'Content-Type':'application/x-www-form-urlencoded'},body});
  settingsTouched=false;
  const s=document.getElementById('saved'); s.style.opacity=1; setTimeout(()=>s.style.opacity=0,1800);
  load(); return false;
}
load(); setInterval(load, 5000);
