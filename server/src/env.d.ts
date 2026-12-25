declare namespace Cloudflare {
  interface Env {
    DOTFILES_BUCKET: R2Bucket;
    /** SSH public keys, one per line (authorized_keys format). */
    DOTFILES_ADMIN_KEYS?: string;
  }
}
