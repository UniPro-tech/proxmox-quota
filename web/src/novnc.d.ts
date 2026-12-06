declare module '@novnc/novnc' {
  export default class RFB extends EventTarget {
    constructor(target: HTMLElement, address: string, options?: { credentials?: { password: string } })
    scaleViewport: boolean
    focus(): void
    disconnect(): void
    sendCtrlAltDel(): void
  }
}
