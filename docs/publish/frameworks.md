---
description: Set the x-autoroute fields from NestJS, FastAPI, Fastify, Express and Spring Boot.
---
# Framework recipes

Each recipe publishes `/orders/{id}` to callers with a token and `/status` to everybody. Other operations stay private.

They all need the same configuration, which maps the scheme `bearerAuth` to a [JWT provider](../auth/jwt.md):

```yaml
# config.yaml
auth:
  oauth: {jwt: {issuer: https://id.example.com, jwks: {uri: https://id.example.com/jwks}}}
rateLimits:
  export: {requests: 5, per: hour, by: user}
defaults:
  auth: {enabled: true, schemes: {bearerAuth: oauth}}
```

Without `auth.enabled`, `security` only documents the API and the gateway checks nothing.

::: tip Give parameters a format
All recipes declare the `id` as a `uuid`. The gateway then refuses anything else, and no private path under `/orders`
can be taken for an id. See [parameters](parameters.md).
:::

## NestJS

With `@nestjs/swagger`:

::: code-group

```ts [orders.controller.ts]
import { Controller, Get, Param, ParseUUIDPipe, Post } from '@nestjs/common'
import { ApiBearerAuth, ApiExtension, ApiOperation, ApiParam } from '@nestjs/swagger'

@Controller()
export class OrdersController {
  @Get('orders/:id')
  @ApiExtension('x-autoroute-expose', true)
  @ApiBearerAuth('bearerAuth')
  @ApiParam({ name: 'id', type: 'string', format: 'uuid' })
  read(@Param('id', ParseUUIDPipe) id: string) {
    return { id }
  }

  @Post('orders/export')
  @ApiExtension('x-autoroute-expose', true)
  @ApiExtension('x-autoroute-rate-limit', 'export')
  @ApiBearerAuth('bearerAuth')
  export() {
    return { status: 'started' }
  }

  @Get('status')
  @ApiExtension('x-autoroute-expose', true)
  @ApiOperation({ security: [] })
  status() {
    return { status: 'ok' }
  }
}
```

```ts [main.ts]
import 'reflect-metadata'
import { Module } from '@nestjs/common'
import { NestFactory } from '@nestjs/core'
import { DocumentBuilder, SwaggerModule } from '@nestjs/swagger'
import { OrdersController } from './orders.controller'

@Module({ controllers: [OrdersController] })
class AppModule {}

async function bootstrap() {
  const app = await NestFactory.create(AppModule)
  const options = new DocumentBuilder().addBearerAuth(undefined, 'bearerAuth').build()
  const document = SwaggerModule.createDocument(app, options)
  SwaggerModule.setup('docs', app, document, { jsonDocumentUrl: 'openapi.json' })
  await app.listen(3000)
}
bootstrap()
```

:::

The document is on `/openapi.json`.

## FastAPI

```python
from typing import Annotated
from uuid import UUID

from fastapi import FastAPI, Security
from fastapi.security import HTTPBearer

app = FastAPI()
bearer = HTTPBearer(scheme_name="bearerAuth")

PUBLIC = {"x-autoroute-expose": True}


@app.get("/orders/{order_id}", openapi_extra=PUBLIC)
def read_order(order_id: UUID, token: Annotated[str, Security(bearer)]):
    return {"id": order_id}


@app.post("/orders/export", openapi_extra=PUBLIC | {"x-autoroute-rate-limit": "export"})
def export_orders(token: Annotated[str, Security(bearer)]):
    return {"status": "started"}


@app.get("/status", openapi_extra=PUBLIC | {"security": []})
def status():
    return {"status": "ok"}


@app.get("/internal/stats")  # not marked: stays private
def stats():
    return {}
```

FastAPI serves the document on `/openapi.json`. `Security(bearer)` puts `bearerAuth` in the document and makes
FastAPI refuse a request without a token. It does not check the token.

## Fastify

With `@fastify/swagger`, in an ES module:

```js
import Fastify from 'fastify'
import swagger from '@fastify/swagger'

const app = Fastify()

await app.register(swagger, {
  openapi: {
    openapi: '3.0.3',
    components: { securitySchemes: { bearerAuth: { type: 'http', scheme: 'bearer' } } },
    security: [{ bearerAuth: [] }],
  },
})

app.get('/orders/:id', {
  schema: {
    'x-autoroute-expose': true,
    params: {
      type: 'object',
      properties: { id: { type: 'string', format: 'uuid' } },
    },
  },
}, async (req) => ({ id: req.params.id }))

app.get('/status', {
  schema: { 'x-autoroute-expose': true, security: [] },
}, async () => ({ status: 'ok' }))

app.get('/openapi.json', { schema: { hide: true } }, async () => app.swagger())

await app.listen({ port: 3000, host: '0.0.0.0' })
```

## Express

With `swagger-jsdoc`, in an ES module called `express.js`:

```js
import express from 'express'
import swaggerJsdoc from 'swagger-jsdoc'

const app = express()

/**
 * @openapi
 * /orders/{id}:
 *   get:
 *     x-autoroute-expose: true
 *     security: [{ bearerAuth: [] }]
 *     parameters:
 *       - { name: id, in: path, required: true, schema: { type: string, format: uuid } }
 *     responses: { 200: { description: The order } }
 */
app.get('/orders/:id', (req, res) => res.json({ id: req.params.id }))

/**
 * @openapi
 * /status:
 *   get:
 *     x-autoroute-expose: true
 *     security: []
 *     responses: { 200: { description: Up } }
 */
app.get('/status', (req, res) => res.json({ status: 'ok' }))

const document = swaggerJsdoc({
  definition: { openapi: '3.0.3', info: { title: 'Orders', version: '1.0.0' } },
  apis: ['./express.js'],
})
app.get('/openapi.json', (req, res) => res.json(document))
app.listen(3000)
```

## Spring Boot

With `springdoc-openapi`, which serves the document on `/v3/api-docs`:

```java
package shop;

import io.swagger.v3.oas.annotations.Operation;
import io.swagger.v3.oas.annotations.enums.SecuritySchemeType;
import io.swagger.v3.oas.annotations.extensions.Extension;
import io.swagger.v3.oas.annotations.extensions.ExtensionProperty;
import io.swagger.v3.oas.annotations.security.SecurityRequirement;
import io.swagger.v3.oas.annotations.security.SecurityScheme;
import java.util.Map;
import java.util.UUID;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.RestController;

@RestController
@SecurityScheme(name = "bearerAuth", type = SecuritySchemeType.HTTP, scheme = "bearer")
@SecurityRequirement(name = "bearerAuth")
class OrdersController {

  @GetMapping("/orders/{id}")
  @Operation(extensions = @Extension(properties =
      @ExtensionProperty(name = "x-autoroute-expose", value = "true", parseValue = true)))
  Map<String, Object> read(@PathVariable UUID id) {
    return Map.of("id", id);
  }

  @GetMapping("/status")
  @Operation(extensions = @Extension(properties = {
      @ExtensionProperty(name = "x-autoroute-expose", value = "true", parseValue = true),
      @ExtensionProperty(name = "x-autoroute-auth", value = "none")}))
  Map<String, Object> status() {
    return Map.of("status", "ok");
  }
}
```

Set `parseValue = true` on `x-autoroute-expose`. Otherwise it is the text `"true"`, which counts as private.

An empty `@SecurityRequirements` does not cancel the requirement of the class. `x-autoroute-auth` with the value `none` does.

## Anything else

The document does not have to come from code. A file in your repository, served by the application, works as well.
What matters is that each version of the service serves **its own** document, so that
[rolling updates](../operate/rollouts.md) send requests to the right pods.
