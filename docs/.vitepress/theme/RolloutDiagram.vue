<template>
  <div class="diagram">
    <svg viewBox="0 0 760 230" role="img" aria-label="During a rolling update, GET /old goes only to old pods, GET /same goes to all pods and GET /new goes only to new pods.">
      <defs>
        <marker id="rollout-tip" markerWidth="5" markerHeight="5" refX="4.5" refY="2.5" orient="auto"><path class="traffic-tip" d="M0 0 5 2.5 0 5z" /></marker>
      </defs>
      <rect class="box" x="20" y="20" width="170" height="44" rx="8" /><text x="105" y="47" text-anchor="middle">GET /old</text>
      <rect class="box" x="20" y="93" width="170" height="44" rx="8" /><text x="105" y="120" text-anchor="middle">GET /same</text>
      <rect class="box" x="20" y="166" width="170" height="44" rx="8" /><text x="105" y="193" text-anchor="middle">GET /new</text>
      <path class="traffic" d="M190 42C320 42 350 55 468 58" marker-end="url(#rollout-tip)" />
      <path class="traffic" d="M190 110C320 110 350 85 468 76" marker-end="url(#rollout-tip)" />
      <path class="traffic" d="M190 120C320 120 350 145 468 154" marker-end="url(#rollout-tip)" />
      <path class="traffic" d="M190 188C320 188 350 175 468 172" marker-end="url(#rollout-tip)" />
      <rect class="box" x="476" y="34" width="264" height="60" rx="8" /><text x="608" y="60" text-anchor="middle">Old pods</text><text class="small" x="608" y="79" text-anchor="middle">document: /old, /same</text>
      <rect class="main" x="476" y="134" width="264" height="60" rx="8" /><text x="608" y="160" text-anchor="middle">New pods</text><text class="small" x="608" y="179" text-anchor="middle">document: /same, /new</text>
    </svg>
  </div>
</template>
