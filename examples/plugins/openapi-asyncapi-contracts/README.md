# openapi-asyncapi-contracts (reference contract-adapter plugin)

Imports contract documents in foreign formats (RL-FR-33):

* `openapi3`: each operation of `paths` becomes a route; `requestBody` JSON schema `required`
  gives required fields, the properties of the first 2xx JSON response give response fields, and
  4xx/5xx response codes give expected rejections.
* `asyncapi2`: the channel named by the contract's `source.channel` becomes an event contract;
  the publish message name is the version written, the subscribe `oneOf` message names are the
  versions read.

Use it from a contract:

```yaml
apiVersion: rolloutlab.io/v1
kind: Contract
id: orders-api-v2
contractKind: api
version: "2"
service: api
serviceVersion: v2
source: {format: openapi3, file: contracts/orders-v2.openapi.yaml}
provenance: {kind: declared, reference: contracts/orders-v2.openapi.yaml}
```

`$ref` is not followed: inline the schemas you want checked.
