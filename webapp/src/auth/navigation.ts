export function navigateSameOrigin(value: string, origin: string, navigate: (url: string) => void): boolean {
  let target: URL;
  try {
    target = new URL(value, origin);
  } catch {
    return false;
  }
  if (target.origin !== origin || target.protocol !== new URL(origin).protocol || target.username || target.password) {
    return false;
  }
  navigate(target.href);
  return true;
}

export function navigateToProvider(url: string, location: Pick<Location, "origin" | "assign"> = window.location): void {
  if (!navigateSameOrigin(url, location.origin, target => location.assign(target))) {
    throw new Error("provider navigation must begin on the Proctor origin");
  }
}
