import sef from "@/assets/bots/sef.webp";
import mimar from "@/assets/bots/mimar.webp";
import yazilimci from "@/assets/bots/yazilimci.webp";
import denetci from "@/assets/bots/denetci.webp";
import test from "@/assets/bots/test.webp";
import sistem from "@/assets/bots/sistem.webp";
import tasarimci from "@/assets/bots/tasarimci.webp";
import urun from "@/assets/bots/urun.webp";
import arastirmaci from "@/assets/bots/arastirmaci.webp";
import kutuphaneci from "@/assets/bots/kutuphaneci.webp";
import pazarlamaci from "@/assets/bots/pazarlamaci.webp";
import metin from "@/assets/bots/metin.webp";
import ozelkalem from "@/assets/bots/ozelkalem.webp";
import sohbet from "@/assets/bots/sohbet.webp";
import sosyal from "@/assets/bots/sosyal.webp";
import yildiz from "@/assets/bots/yildiz.webp";
import satis from "@/assets/bots/satis.webp";
import ik from "@/assets/bots/ik.webp";
import asistan from "@/assets/bots/asistan.webp";

const PORTRAITS = { sef, mimar, yazilimci, denetci, test, sistem, tasarimci, urun, arastirmaci, kutuphaneci, pazarlamaci, metin, ozelkalem, sohbet, sosyal, yildiz, satis, ik, asistan };

const PORTRAIT_OF: Record<string, keyof typeof PORTRAITS> = {
  amadeus: "sef", architect: "mimar", coder: "yazilimci", yazilimci: "yazilimci", reviewer: "denetci", qa: "test",
  devops: "sistem", designer: "tasarimci", product: "urun", researcher: "arastirmaci", librarian: "kutuphaneci",
  marketer: "pazarlamaci", copywriter: "metin", "chief-of-staff": "ozelkalem", companion: "sohbet", influencer: "sosyal",
  "satis-elemani": "satis", "ik-uzmani": "ik", "kisisel-asistan": "asistan",
  gelistirici: "yazilimci", kontrolcu: "denetci", kariyer: "ik", youtube: "sosyal", firsatlar: "satis",
};

// A bot made from a template and saved with a taken id ends in -2, -3 ...
export function botPortrait(agentId: string): string {
  const id = agentId.toLocaleLowerCase("en-US");
  return PORTRAITS[PORTRAIT_OF[id] ?? PORTRAIT_OF[id.replace(/-\d+$/u, "")] ?? "yildiz"];
}
