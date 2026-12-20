import { Alert } from '@heroui/react'

/** Why something the user asked for did not happen, in the server's words. */
export function Problem({ title, text }: { title: string; text: string }) {
  return (
    <Alert status="danger">
      <Alert.Indicator />
      <Alert.Content>
        <Alert.Title>{title}</Alert.Title>
        <Alert.Description>{text}</Alert.Description>
      </Alert.Content>
    </Alert>
  )
}
