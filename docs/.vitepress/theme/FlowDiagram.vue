<template>
  <div class="diagram">
    <svg viewBox="0 0 760 300" role="img" aria-label="openapi-autoroute reads the OpenAPI documents of the services and writes routes and policies to the Kubernetes API. The gateway follows them. Requests go from clients through the gateway to the services, never through openapi-autoroute.">
      <defs>
        <marker id="flow-tip" markerWidth="8" markerHeight="8" refX="7" refY="4" orient="auto"><path class="tip" d="M0 0 8 4 0 8z" /></marker>
        <marker id="flow-traffic" markerWidth="5" markerHeight="5" refX="4.5" refY="2.5" orient="auto"><path class="traffic-tip" d="M0 0 5 2.5 0 5z" /></marker>
      </defs>
      <rect class="main" x="300" y="20" width="170" height="60" rx="8" />
      <text x="385" y="55" text-anchor="middle">openapi-autoroute</text>
      <rect class="box" x="20" y="20" width="180" height="60" rx="8" />
      <text x="110" y="46" text-anchor="middle">Kubernetes API</text>
      <text class="small" x="110" y="65" text-anchor="middle">HTTPRoutes, policies</text>
      <path class="line" d="M300 50H208" marker-end="url(#flow-tip)" />
      <text class="small" x="254" y="42" text-anchor="middle">writes</text>
      <path class="line" d="M590 190C590 110 560 50 478 50" marker-end="url(#flow-tip)" />
      <text class="small" x="590" y="92">reads /openapi.json</text>
      <rect class="box" x="300" y="200" width="170" height="60" rx="8" />
      <text x="385" y="226" text-anchor="middle">Your gateway</text>
      <text class="small" x="385" y="245" text-anchor="middle">checks, limits, routes</text>
      <path class="line" d="M110 80C110 150 250 150 330 194" marker-end="url(#flow-tip)" />
      <text class="small" x="150" y="140">follows</text>
      <rect class="box" x="20" y="200" width="180" height="60" rx="8" />
      <text x="110" y="235" text-anchor="middle">Clients</text>
      <path class="traffic" d="M200 230H292" marker-end="url(#flow-traffic)" />
      <path class="traffic" d="M470 230H562" marker-end="url(#flow-traffic)" />
      <text class="small" x="516" y="221" text-anchor="middle">requests</text>
      <rect class="box" x="570" y="200" width="170" height="60" rx="8" />
      <text x="655" y="235" text-anchor="middle">Your services</text>
    </svg>
  </div>
</template>
