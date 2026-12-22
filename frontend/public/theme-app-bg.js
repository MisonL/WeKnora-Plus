(function(){
  var t=localStorage.getItem('WeKnora_theme')||'light';
  if(t==='system')t=window.matchMedia('(prefers-color-scheme:dark)').matches?'dark':'light';
  var bg=t==='dark'?'#181818':'#eee';
  var el=document.getElementById('app');
  if(el){ el.style.background=bg; el.style.minHeight='100%'; }
})();
