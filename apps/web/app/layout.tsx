import "./globals.css";
import Link from "next/link";
import { I18nProvider } from "@/components/I18n";
import { LangSwitch } from "@/components/LangSwitch";
import { t } from "@/lib/i18n";
import { currentLang } from "@/lib/lang";

export const metadata = { title: "RolloutLab", description: "Release rollout rehearsal lab" };

export default async function RootLayout({ children }: { children: React.ReactNode }) {
  const lang = await currentLang();
  return (
    <html lang={lang}>
      <body>
        <I18nProvider lang={lang}>
          <a href="#main" className="skip">{t(lang, "skip")}</a>
          <header className="top">
            <Link href="/" className="brand">{t(lang, "appName")}</Link>
            <nav aria-label="main">
              <Link href="/">{t(lang, "projects")}</Link>
            </nav>
            <LangSwitch />
          </header>
          <main id="main" tabIndex={-1}>{children}</main>
          <footer><p>{t(lang, "notSafeNote")}</p></footer>
        </I18nProvider>
      </body>
    </html>
  );
}
