'use strict';
const $=id=>document.getElementById(id);
const esc=s=>String(s??'').replace(/[&<>"']/g,c=>'&#'+c.charCodeAt(0)+';');
const states={done:'Готово',running:'В работе',pending:'В очереди',failed:'Ошибка',cancelled:'Отменена'};
const kinds={pi:'Расчёт π',wasm:'WebAssembly',local:'Программа'};
const gb=m=>m>=1024?+(m/1024).toFixed(2)+' ГиБ':Math.round(m)+' МиБ';
const fmt=n=>+n.toFixed(2);
const when=t=>t?new Date(t*1000).toLocaleString('ru-RU',{day:'2-digit',month:'2-digit',hour:'2-digit',minute:'2-digit'}):'—';
const jobname=j=>j.Name||kinds[j.Kind]||j.ID;
const duration=j=>j.State==='running'?Math.max(0,Math.floor(Date.now()/1000)-j.Started)+' с':!['done','failed'].includes(j.State)?'—':j.DurationMS<1000?j.DurationMS+' мс':fmt(j.DurationMS/1000)+' с';
let key=sessionStorage.getItem('admin')||'', data={Nodes:[],Jobs:[],Keys:[]},page=0,tab='home',last,detailID,noticeTimer;
const box=$('modal');
function notice(text){$('toast').hidden=false;$('toast').textContent=text;clearTimeout(noticeTimer);noticeTimer=setTimeout(()=>$('toast').hidden=true,3300)}
function error(err){if(box.open)$('error').textContent=err.message;else notice(err.message)}
function modal(title,html){
 detailID=null;$('title').textContent=title;$('content').innerHTML=html;$('error').textContent='';
 if(!box.open)box.showModal();
 box.scrollTop=0
}
$('close').onclick=()=>box.close();
box.onclose=()=>{detailID=null;$('content').replaceChildren()};
function logout(){key='';sessionStorage.removeItem('admin');$('shell').hidden=true;$('login').hidden=false;box.close();$('token').value='';data={Nodes:[],Jobs:[],Keys:[]};$('problem').textContent=''}
$('logout').onclick=logout;
async function api(path,body={}){
 const res=await fetch('/'+path,{method:'POST',headers:{Authorization:'Bearer '+key,'Content-Type':'application/json'},body:JSON.stringify(body),signal:AbortSignal.timeout(20000)});
 if(res.status===401){logout();throw Error('Неверный ключ администратора')}
 if(!res.ok)throw Error((await res.text()).slice(0,260)||'Ошибка Main');
 return res.json()
}
const act=(Action,props)=>api('action',{Action,...props});
let busy=false;
async function refresh(){
 if(!key||busy)return;
 busy=true;
 try{
  const k=key;const response=await api('status');if(key!==k)return;
  data=response;$('shell').hidden=false;$('login').hidden=true;
  $('health').textContent='На связи';$('health').className='';
  $('clock').textContent='Обновлено в '+new Date().toLocaleTimeString('ru-RU');
  render();
  if(box.open&&detailID){const current=data.Jobs.find(j=>j.ID===detailID);if(current&&current.State!==last)await detail(current.ID)}
 }catch(e){
  $('health').textContent='Нет связи';$('health').className='off';
  $('problem').textContent=e.message;
 }finally{busy=false}
}
$('auth').onsubmit=async e=>{e.preventDefault();key=$('token').value.trim();await refresh();if(key&&!$('shell').hidden){sessionStorage.setItem('admin',key);$('token').value=''}};
setInterval(refresh,2000);refresh();
document.querySelectorAll('nav button').forEach(btn=>btn.onclick=()=>{
 tab=btn.dataset.tab;page=0;
 document.querySelectorAll('nav button').forEach(b=>b.classList.toggle('selected',b===btn));
 $('page').textContent=tab==='home'?'Обзор кластера':btn.textContent;
 $('overview').hidden=tab!=='home';$('devices').hidden=tab==='jobs';$('keys').hidden=tab!=='nodes';$('tasks').hidden=tab==='nodes';render()
});
function bar(v,max,cls=''){return `<div class="track ${cls}"><span style="width:${max?Math.min(100,Math.max(0,v/max*100)):0}%"></span></div>`}
function badge(state,text){return `<span class="status ${esc(state)}">${esc(text||states[state])}</span>`}
function activity(n){return n.Paused?'pending':n.Free.CPU<n.Total.CPU?'running':'done'}
function network(nodes){
 const small=innerWidth<700,W=small?360:680,H=small?215:230,X=W/2,Y=H/2;
 const visible=nodes.slice(0,small?4:8), colors={done:'#60e1be',running:'#77b7ff',pending:'#ffd085'};
 let paths='',labels='';
 visible.forEach((n,i)=>{
  const left=i%2===0,k=left?Math.ceil(visible.length/2):Math.floor(visible.length/2);
  const x=left?W*.17:W*.83,y=k===1?Y:28+(H-56)*Math.floor(i/2)/(k-1);
  const c=colors[activity(n)],w=small?102:152;
  paths+=`<path d="M${X} ${Y} C${(x+X)/2} ${Y},${(x+X)/2} ${y},${x} ${y}" stroke="${c}" stroke-opacity=".75" stroke-width="1.6" fill="none"/>`;
  labels+=`<g transform="translate(${x},${y})"><rect x="-${w/2}" y="-22" width="${w}" height="44" rx="8" fill="#204666" stroke="#5282a0"/><circle cx="${-w/2+12}" cy="-6" r="3.5" fill="${c}"/><text x="${-w/2+21}" y="-2" font-size="${small?11:13}" fill="white" font-weight="600">${esc(n.Name.length>(small?11:17)?n.Name.slice(0,small?10:16)+'…':n.Name)}</text><text x="${-w/2+10}" y="14" font-size="${small?10:11}" fill="#b9d8ec">${n.Total.CPU} CPU · ${gb(n.Total.MiB)}</text></g>`
 });
 $('network').innerHTML=`<svg role="img" aria-label="Сеть Main и подключённых агентов" viewBox="0 0 ${W} ${H}"><g transform="translate(${X} ${Y})" stroke="#64acd1" stroke-opacity=".28" fill="none"><ellipse rx="${W*.41}" ry="87"/><ellipse rx="${W*.33}" ry="62" transform="rotate(-13)"/><circle r="77" stroke-dasharray="3 5"/></g>${paths}${labels}<g transform="translate(${X} ${Y})" text-anchor="middle"><circle r="49" fill="#24537b" stroke="#4995b6"/><circle r="41" fill="#163456" stroke="#7ee1de" stroke-width="2"/><g stroke="#86eee2" fill="none" stroke-width="2"><rect x="-15" y="-22" width="30" height="10" rx="3"/><rect x="-15" y="-8" width="30" height="10" rx="3"/><path d="M-10 -17h5M-10 -3h5"/></g><text y="23" fill="white" font-weight="600">Main</text></g>${nodes.length===0?`<text x="${X}" y="${H-10}" fill="#b1d1e8" font-size="13" text-anchor="middle">Ожидание первого устройства</text>`:''}</svg>`;
 $('counts').textContent='В сети: '+nodes.length+(visible.length<nodes.length?' · показано '+visible.length:'')
}
window.addEventListener('resize',()=>network(data.Nodes));
function render(){
 const ns=data.Nodes,js=data.Jobs;
 network(ns);
 const sum=f=>ns.reduce((s,n)=>s+f(n),0);
 const m=(name,attr,format,cls)=>{let total=sum(n=>n.Total[attr]),used=sum(n=>n['Used'+attr]),available=sum(n=>n.Paused?0:n.Free[attr]);
 return `<div class="metric"><div><b>${name}</b><strong>${format(used)}</strong><span class="muted">из ${format(total)}</span></div>${bar(used,total,cls)}<small>Для новых задач доступно ${format(available)}${attr==='CPU'?' CPU':''}</small></div>`};
 $('meters').innerHTML=m('CPU','CPU',fmt,'')+m('Память','MiB',gb,'ram')+'<div class="queue">'+['running','pending','done'].map(s=>`<div><b>${js.filter(j=>j.State===s).length}</b>${states[s]}</div>`).join('')+'</div>';
 $('nc').textContent=ns.length;$('jc').textContent=js.length;
 $('nodes').innerHTML=ns.map(n=>`<tr><td><b>${esc(n.Name)}</b><small>${esc(n.OS)}${n.Profiles?.length?' · '+esc(n.Profiles.join(', ')):''}</small></td><td>${badge(activity(n),n.Paused?'Пауза':activity(n)==='running'?'Работает':'Свободен')}</td><td>${fmt(n.UsedCPU)} / ${n.Total.CPU}${bar(n.UsedCPU,n.Total.CPU)}</td><td>${gb(n.UsedMiB)} / ${gb(n.Total.MiB)}${bar(n.UsedMiB,n.Total.MiB,'ram')}</td><td>${esc(n.GPU)||'—'}${n.GPU&&!n.GPUFree?' · занята':''}</td><td>${js.filter(j=>j.Worker===n.Name&&j.State==='running').length}</td><td><button class="link" data-do="${n.Paused?'resume':'pause'}" data-name="${esc(n.Name)}">${n.Paused?'Продолжить':'Пауза'}</button></td></tr>`).join('')||'<tr><td colspan="7" class="empty">Подключите агент Windows или Docker, чтобы начать расчёты.</td></tr>';
 $('keylist').innerHTML=data.Keys.map(k=>`<div class="key"><b>${esc(k)}</b><button class="danger" data-do="revoke" data-name="${esc(k)}">Отозвать ключ</button></div>`).join('')||'<p class="empty">Индивидуальные ключи ещё не выпущены</p>';
 jobs()
}
function jobs(){
 const q=$('query').value.toLowerCase(),f=$('filter').value;
 const all=data.Jobs.filter(j=>(!f||j.State===f)&&[j.Name,j.ID,j.Worker,j.Target,j.Profile,kinds[j.Kind]].join(' ').toLowerCase().includes(q)).reverse();
 const pages=Math.ceil(all.length/12);page=Math.max(0,Math.min(pages-1,page));
 $('jobs').innerHTML=all.slice(12*page,12*page+12).map(j=>`<tr><td><button class="link" data-id="${j.ID}">${esc(jobname(j))}</button><small>${esc(j.Profile||kinds[j.Kind])} · ${j.ID.slice(0,6)}</small></td><td>${badge(j.State)}</td><td>${esc(j.Worker||j.Target)||'Автовыбор'}</td><td>${j.CPU} CPU · ${gb(j.MiB)}${j.GPU?' · GPU':''}</td><td>${when(j.Created)}</td><td>${duration(j)}</td><td><button class="link" data-id="${j.ID}">Открыть</button></td></tr>`).join('')||`<tr><td colspan="7" class="empty">${data.Jobs.length?'Совпадений нет':'Здесь появятся задания и результаты вычислений.'}</td></tr>`;
 $('pager').innerHTML=pages>1?`<button data-shift="-1" ${!page?'disabled':''}>Назад</button>${page+1} / ${pages}<button data-shift="1" ${page+1>=pages?'disabled':''}>Далее</button>`:''
}
$('filter').onchange=$('query').oninput=()=>{page=0;jobs()};
function bind(form,fn){$(form).onsubmit=async e=>{e.preventDefault();const button=e.submitter;button.disabled=true;$('error').textContent='';try{await fn()}catch(err){error(err)}finally{button.disabled=false}}}
$('new').onclick=()=>{
 const profiles=[...new Set(data.Nodes.flatMap(n=>n.Profiles||[]))];
 modal('Новая задача',`<form id="submitJob">
 <label>Название<input id="name" maxlength="64" placeholder="Например, обработка выборки"></label>
 <label>Тип вычисления<select id="kind"><option value="pi">Тест · расчёт π</option><option value="wasm">Свой файл WebAssembly (WASI)</option><option value="local">Программа на устройстве</option></select></label>
 <div id="piFields"><label>Число шагов<input type="number" id="steps" value="10000000" min="1" max="10000000000"></label></div>
 <div id="wasmFields" hidden><label>Файл .wasm до 8 МиБ<input type="file" id="wasm" accept=".wasm"></label></div>
 <div id="localFields" hidden><label>Профиль программы<input list="profiles" id="profile" placeholder="Имя из файла profiles.json"></label><datalist id="profiles">${profiles.map(p=>`<option value="${esc(p)}"></option>`).join('')}</datalist><label><input id="gpu" type="checkbox"> Выделить GPU NVIDIA</label></div>
 <div id="inputFields" hidden><label>Входные данные · stdin<textarea id="input" rows="3" placeholder="Текст или JSON до 64 КиБ"></textarea></label><label><input type="checkbox" id="batch"> Отдельная задача на каждую непустую строку</label></div>
 <label>Устройство<select id="target"><option value="">Любое подходящее</option>${data.Nodes.map(n=>`<option value="${esc(n.Name)}">${esc(n.Name)} · ${n.Free.CPU} CPU · ${gb(n.Free.MiB)}${n.Paused?' · пауза':''}</option>`).join('')}</select></label>
 <div class="row"><label>CPU<input id="cpu" value="1" type="number" min="1" max="4096" required></label><label>Память, МиБ<input id="memory" value="512" type="number" min="128" required></label><label>Тайм-аут, с<input id="timeout" value="300" min="1" max="86400" type="number" required></label></div>
 <p class="muted" id="hint"></p><div class="actions"><button class="primary">Поставить в очередь</button></div>
 </form>`);
 const sync=()=>{
  const kind=$('kind').value;
  for(const name of ['pi','wasm','local'])$(name+'Fields').hidden=kind!==name;
  $('cpu').disabled=kind==='wasm';if(kind==='wasm')$('cpu').value=1;
  $('steps').disabled=kind!=='pi';$('inputFields').hidden=kind==='pi';
  $('hint').textContent={pi:'Проверка параллельной работы CPU. Для 32 ГиБ укажите 32768 МиБ.',wasm:'WASI Preview 1 · один CPU. Доступ к файлам хоста и сети не предоставляется.',local:'Агент запускает только программу, настроенную владельцем устройства.'}[kind]
 };
 $('kind').onchange=sync;sync();
 bind('submitJob',async()=>{
  const kind=$('kind').value;
  const t={Kind:kind,CPU:+$('cpu').value,MiB:+$('memory').value,Target:$('target').value,Timeout:+$('timeout').value,Name:$('name').value.trim(),Steps:+$('steps').value||0};
  if(kind==='wasm'){
   const file=$('wasm').files[0];if(!file||file.size>8388608)throw Error('Выберите модуль до 8 МиБ');
   t.Binary=await new Promise((ok,no)=>{const reader=new FileReader();reader.onload=()=>ok(reader.result.split(',')[1]);reader.onerror=no;reader.readAsDataURL(file)});
   t.Name||=file.name;
  }
  if(kind==='local'){t.Profile=$('profile').value.trim();t.GPU=$('gpu').checked;t.Name||=t.Profile}
  if(kind!=='pi'){
   t.Input=$('input').value;
   if($('batch').checked){t.Batch=t.Input.split(/\r?\n/).filter(s=>s.trim());t.Input='';if(!t.Batch.length)throw Error('Добавьте хотя бы одну строку')}
  }
  await api('submit',t);box.close();$('filter').value=$('query').value='';page=0;
  if(tab==='nodes')document.querySelector('[data-tab=jobs]').click();
  notice('Добавлено задач: '+(t.Batch?.length||1));await refresh()
 })
};
$('add').onclick=()=>{
 modal('Подключить устройство',`<form id="pair"><label>Имя устройства<input id="device" maxlength="64" placeholder="Home-PC" required></label>
 <div class="row"><label>CPU<input id="dcpu" type="number" required value="2" min="1" max="4096"></label><label>Память, МиБ<input id="dmem" type="number" required value="2048" min="128"></label></div>
 <p class="muted">Укажите уникальное имя без пробелов. Ключ будет показан один раз.</p><div class="actions"><button class="primary">Выпустить ключ</button></div></form>`);
 bind('pair',async()=>{
  const name=$('device').value.trim(),cpu=+$('dcpu').value,mem=+$('dmem').value;
  const res=await act('issue',{Name:name});
  const local=location.protocol==='http:';
  const base=local?'http://127.0.0.1:'+location.port:location.origin;
  const cmd=`worker -server ${base} -name ${name} -cpu ${cpu} -memory-mib ${mem}`;
  modal('Ключ для '+name,`<p>Сохраните ключ. После закрытия окна он больше не отображается.</p><pre id="secret">${esc(res.Token)}</pre><button id="copy">Скопировать ключ</button>
  <h3>Windows · PowerShell</h3><pre>$env:CLUSTER_WORKER_TOKEN = Read-Host 'Worker token'
.\\cluster.exe ${esc(cmd)}</pre>
  <h3>Docker</h3><p class="muted">Запишите в worker.env строку CLUSTER_WORKER_TOKEN=ключ. Сначала загрузите образ из архива.</p>
  <pre>docker run -d ${local?'--network container:orbita-main ':''}--env-file worker.env --cpus=${cpu} --memory=${mem}m --memory-swap=${mem}m local/cluster-node:1.0 ${esc(local?cmd.replace(base,'http://127.0.0.1:8080'):cmd)} -profiles /opt/orbita/docker.json</pre>${local?'<p class="muted">Локальный режим. Команда Docker рассчитана на Main из комплекта Compose. Для других ПК нужен HTTPS-адрес VPS.</p>':''}`);
  $('copy').onclick=async()=>{try{await navigator.clipboard.writeText(res.Token);$('copy').textContent='Скопировано'}catch{$('copy').textContent='Выделите ключ вручную'}};
  await refresh()
 })
};
function reason(j){
 const candidates=data.Nodes.filter(n=>!j.Target||j.Target===n.Name);
 if(!candidates.length)return 'Нет подключённого устройства для этой задачи.';
 if(candidates.every(n=>n.Paused))return 'Выдача заданий приостановлена.';
 if(j.Kind==='local'&&!candidates.some(n=>n.Profiles?.includes(j.Profile)))return 'Нужен профиль '+j.Profile+'.';
 if(j.GPU&&!candidates.some(n=>n.GPUFree))return 'Нет свободной видеокарты.';
 if(!candidates.some(n=>n.Free.CPU>=j.CPU&&n.Free.MiB>=j.MiB))return 'Недостаточно свободных CPU или памяти на одном устройстве.';
 return 'Ожидание опроса подходящим агентом.'
}
async function detail(id){
 const j=await act('detail',{ID:id}), item=data.Jobs.find(t=>t.ID===id)||j;
 if(detailID!==id)return;
 const active=['pending','running'].includes(item.State);
 modal(jobname(j),`${badge(item.State)} <span class="muted">${esc(item.Worker||j.Target||'Автовыбор')} · ${duration(item)}</span>
 <p style="margin-top:14px">${esc(j.Profile||kinds[j.Kind])} · ${j.CPU} CPU · ${gb(j.MiB)}${j.GPU?' · GPU':''} · ${j.Timeout} с</p>
 <small>${j.ID}</small>
 ${item.State==='pending'?`<p>${esc(reason(j))}</p>`:''}
 ${j.Kind==='pi'?`<p>Шагов: ${j.Steps}</p>`:''}
 ${j.Input?`<h3>Входные данные</h3><pre>${esc(j.Input)}</pre>`:''}
 ${j.Error?`<pre class="danger">${esc(j.Error)}</pre>`:''}
 ${j.Output||j.State==='done'?`<h3>Результат</h3><pre>${esc(j.Output||j.Pi||'Пустой вывод')}</pre><button id="download">Скачать вывод</button>`:''}
 <div class="actions"><button class="danger" data-do="${active?'cancel':'delete'}" data-job="${id}">${active?'Отменить задачу':'Удалить'}</button><button class="primary" data-do="repeat" data-job="${id}">Повторить</button></div>`);
 detailID=id;last=item.State;
 if($('download'))$('download').onclick=()=>{const a=document.createElement('a');a.href=URL.createObjectURL(new Blob([j.Output||String(j.Pi||'')],{type:'text/plain'}));a.download=j.ID+'.txt';a.click();setTimeout(()=>URL.revokeObjectURL(a.href),2000)}
}
document.addEventListener('click',async e=>{
 const b=e.target.closest('button');if(!b)return;
 const d=b.dataset;
 try{
  if(d.shift){page+=Number(d.shift);jobs()}
  if(d.id){detailID=d.id;await detail(d.id)}
  if(d.do){
   if(['delete','cancel','revoke'].includes(d.do)&&!confirm({delete:'Удалить задачу и её результат?',cancel:'Остановить задачу?',revoke:'Отозвать ключ устройства?'}[d.do]))return;
   await act(d.do,{ID:d.job,Name:d.name});box.close();notice('Изменения сохранены');await refresh()
  }
 }catch(err){error(err)}
});
