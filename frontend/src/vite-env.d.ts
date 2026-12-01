/// <reference types="svelte" />
/// <reference types="vite/client" />

declare module 'virtual:demo-methods' {
  const methods: Record<number, string>;
  export default methods;
}
