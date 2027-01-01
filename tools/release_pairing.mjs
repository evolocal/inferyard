import { createCipheriv, createDecipheriv, randomBytes } from 'node:crypto'
import { readFileSync } from 'node:fs'

const [operation, scope] = process.argv.slice(2)
const key = Buffer.from(process.env.RELEASE_PAIRING_KEY, 'base64')
const data = readFileSync(0)
if (key.length !== 32 || !scope) throw new Error('Invalid private relay configuration')
if (operation === 'send') {
  const nonce = randomBytes(12)
  const cipher = createCipheriv('aes-256-gcm', key, nonce)
  cipher.setAAD(Buffer.from(scope))
  process.stdout.write(Buffer.concat([nonce, cipher.update(data), cipher.final(), cipher.getAuthTag()]))
} else if (operation === 'receive') {
  const cipher = createDecipheriv('aes-256-gcm', key, data.subarray(0, 12))
  cipher.setAAD(Buffer.from(scope))
  cipher.setAuthTag(data.subarray(-16))
  process.stdout.write(Buffer.concat([cipher.update(data.subarray(12, -16)), cipher.final()]))
} else {
  throw new Error('Invalid relay operation')
}
