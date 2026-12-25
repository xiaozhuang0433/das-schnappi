/** 轻提示的种类 */
export type ToastType = 'info' | 'success' | 'error';

/** 一条轻提示 */
export interface ToastItem {
  id: number;
  text: string;
  type: ToastType;
}
